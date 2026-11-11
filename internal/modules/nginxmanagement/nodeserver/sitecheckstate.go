package nodeserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Actions of the node-owned site-check health alert state protocol. The
// transition state used to live in the controller database; the node database
// owns it now, so a relocated site checker writes the same record where the
// node module can read it.
const (
	// ActionSiteCheckStateGet returns one site's alert state, or found=false.
	ActionSiteCheckStateGet = "sitecheck.state_get"
	// ActionSiteCheckStateUpsert creates or updates the alert state of one
	// site, identified by site_key.
	ActionSiteCheckStateUpsert = "sitecheck.state_upsert"
)

// SiteCheckState is the alert transition state as it travels over the module
// protocol. It is deliberately not model.SiteHealthAlertState: the wire shape
// has no row timestamps, and the controller only reads and writes the fields
// the alert policy decides on.
type SiteCheckState struct {
	ID                  uint64     `json:"id"`
	SiteKey             string     `json:"site_key"`
	LastStatus          string     `json:"last_status"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	FailureNotified     bool       `json:"failure_notified"`
	LastNotifiedAt      *time.Time `json:"last_notified_at"`
}

// SiteCheckStateGetResult is the sitecheck.state_get response. A site without a
// stored state reports Found=false and is not an error.
type SiteCheckStateGetResult struct {
	OK    bool           `json:"ok"`
	Found bool           `json:"found"`
	State SiteCheckState `json:"state"`
}

// SiteCheckStateUpsertParams is the sitecheck.state_upsert payload.
type SiteCheckStateUpsertParams struct {
	State SiteCheckState `json:"state"`
}

// SiteCheckStateUpsertResult is the sitecheck.state_upsert response. The state
// carries the row identity the database owns, so the caller can keep updating
// the same record.
type SiteCheckStateUpsertResult struct {
	OK    bool           `json:"ok"`
	State SiteCheckState `json:"state"`
}

// newSiteCheckState converts a stored row to the wire shape.
func newSiteCheckState(row model.SiteHealthAlertState) SiteCheckState {
	return SiteCheckState{
		ID:                  row.ID,
		SiteKey:             row.SiteKey,
		LastStatus:          row.LastStatus,
		ConsecutiveFailures: row.ConsecutiveFailures,
		FailureNotified:     row.FailureNotified,
		LastNotifiedAt:      row.LastNotifiedAt,
	}
}

// GetSiteCheckState returns the alert state of siteKey. A missing state is a
// successful not-found result, not an error: the first evaluation of a site has
// no state yet.
func (s *Store) GetSiteCheckState(ctx context.Context, siteKey string) (SiteCheckStateGetResult, error) {
	key := strings.TrimSpace(siteKey)
	if key == "" {
		return SiteCheckStateGetResult{}, errors.New("sitecheck.state_get requires a site_key")
	}
	var row model.SiteHealthAlertState
	err := s.db.WithContext(ctx).Where("site_key = ?", key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return SiteCheckStateGetResult{OK: true, Found: false}, nil
	}
	if err != nil {
		return SiteCheckStateGetResult{}, fmt.Errorf("read site check state %q: %w", key, err)
	}
	return SiteCheckStateGetResult{OK: true, Found: true, State: newSiteCheckState(row)}, nil
}

// UpsertSiteCheckState stores the alert state of one site. The site key is the
// record identity: a missing row is created, an existing row is updated in
// place so its id and creation timestamp survive, and the incoming id is never
// used as the primary key.
func (s *Store) UpsertSiteCheckState(ctx context.Context, state SiteCheckState) (SiteCheckStateUpsertResult, error) {
	key := strings.TrimSpace(state.SiteKey)
	if key == "" {
		return SiteCheckStateUpsertResult{}, errors.New("sitecheck.state_upsert requires a site_key")
	}
	var existing model.SiteHealthAlertState
	err := s.db.WithContext(ctx).Where("site_key = ?", key).First(&existing).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		record := model.SiteHealthAlertState{
			SiteKey:             key,
			LastStatus:          state.LastStatus,
			ConsecutiveFailures: state.ConsecutiveFailures,
			FailureNotified:     state.FailureNotified,
			LastNotifiedAt:      state.LastNotifiedAt,
		}
		if err := s.db.WithContext(ctx).Create(&record).Error; err != nil {
			return SiteCheckStateUpsertResult{}, fmt.Errorf("create site check state %q: %w", key, err)
		}
	case err != nil:
		return SiteCheckStateUpsertResult{}, fmt.Errorf("find site check state %q: %w", key, err)
	default:
		updates := map[string]any{
			"last_status":          state.LastStatus,
			"consecutive_failures": state.ConsecutiveFailures,
			"failure_notified":     state.FailureNotified,
			"last_notified_at":     state.LastNotifiedAt,
		}
		if err := s.db.WithContext(ctx).Model(&existing).Updates(updates).Error; err != nil {
			return SiteCheckStateUpsertResult{}, fmt.Errorf("update site check state %q: %w", key, err)
		}
	}

	// Read the stored row back so the response reports the identity the
	// database actually owns, which a conflicting insert does not guarantee.
	var stored model.SiteHealthAlertState
	if err := s.db.WithContext(ctx).Where("site_key = ?", key).First(&stored).Error; err != nil {
		return SiteCheckStateUpsertResult{}, fmt.Errorf("read site check state %q: %w", key, err)
	}
	return SiteCheckStateUpsertResult{OK: true, State: newSiteCheckState(stored)}, nil
}
