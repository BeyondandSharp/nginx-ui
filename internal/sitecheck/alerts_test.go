package sitecheck

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// memorySiteHealthAlertStore is an in-memory SiteHealthAlertStore. The alert
// transitions used to read and write the controller database; they now write
// the node-owned store, so the tests keep the notification database but do not
// need a node module host.
type memorySiteHealthAlertStore struct {
	mu     sync.Mutex
	nextID uint64
	states map[string]*model.SiteHealthAlertState
}

func newMemorySiteHealthAlertStore() *memorySiteHealthAlertStore {
	return &memorySiteHealthAlertStore{states: make(map[string]*model.SiteHealthAlertState)}
}

func (s *memorySiteHealthAlertStore) Get(_ context.Context, siteKey string) (*model.SiteHealthAlertState, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[siteKey]
	if !ok {
		return nil, false, nil
	}
	return cloneSiteHealthAlertState(state), true, nil
}

func (s *memorySiteHealthAlertStore) Save(_ context.Context, state *model.SiteHealthAlertState) error {
	if state == nil {
		return errors.New("site health alert state is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.states[state.SiteKey]; ok {
		// The site key is the record identity: an update keeps the id and the
		// creation timestamp of the stored row.
		state.ID = existing.ID
		state.CreatedAt = existing.CreatedAt
	} else if state.ID == 0 {
		s.nextID++
		state.ID = s.nextID
	}
	s.states[state.SiteKey] = cloneSiteHealthAlertState(state)
	return nil
}

// cloneSiteHealthAlertState copies a state so a caller cannot mutate the stored
// record without going through Save.
func cloneSiteHealthAlertState(state *model.SiteHealthAlertState) *model.SiteHealthAlertState {
	clone := *state
	if state.LastNotifiedAt != nil {
		notifiedAt := *state.LastNotifiedAt
		clone.LastNotifiedAt = &notifiedAt
	}
	return &clone
}

func TestSiteHealthAlertTransitionsAreDeduplicated(t *testing.T) {
	originalDB := model.UseDB()
	originalNotification := query.Notification
	originalExternalNotify := query.ExternalNotify
	originalNow := siteHealthAlertNow

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	if err := db.AutoMigrate(&model.Notification{}, &model.ExternalNotify{}); err != nil {
		t.Fatalf("failed to migrate test database: %v", err)
	}
	model.Use(db)
	testQuery := query.Use(db)
	query.Notification = &testQuery.Notification
	query.ExternalNotify = &testQuery.ExternalNotify

	store := newMemorySiteHealthAlertStore()
	restoreStore := setSiteHealthAlertStore(store)
	now := time.Date(2026, time.July, 30, 12, 0, 0, 0, time.UTC)
	siteHealthAlertNow = func() time.Time { return now }
	t.Cleanup(func() {
		restoreStore()
		model.Use(originalDB)
		query.Notification = originalNotification
		query.ExternalNotify = originalExternalNotify
		siteHealthAlertNow = originalNow
	})

	config := &model.SiteConfig{
		SiteKey:  "example.conf|https://example.com:443",
		SiteName: "example.conf",
		HealthCheckAlert: &model.SiteHealthAlertConfig{
			Enabled:          true,
			StatusCodes:      []int{httpStatusBadGateway},
			FailureThreshold: 2,
			RecoveryEnabled:  true,
			CooldownSeconds:  900,
		},
	}
	failure := &SiteInfo{
		Status:                      StatusOffline,
		StatusCode:                  httpStatusBadGateway,
		Error:                       "Unexpected status code: 502",
		EffectiveHealthCheckEnabled: true,
	}

	evaluateSiteHealthAlert(config, failure)
	assertNotificationCount(t, db, 0)
	evaluateSiteHealthAlert(config, failure)
	assertNotificationCount(t, db, 1)
	evaluateSiteHealthAlert(config, failure)
	assertNotificationCount(t, db, 1)

	unselectedFailure := &SiteInfo{
		Status:                      StatusError,
		StatusCode:                  500,
		Error:                       "Unexpected status code: 500",
		EffectiveHealthCheckEnabled: true,
	}
	evaluateSiteHealthAlert(config, unselectedFailure)
	assertNotificationCount(t, db, 1)

	recovery := &SiteInfo{
		Status:                      StatusOnline,
		StatusCode:                  200,
		EffectiveHealthCheckEnabled: true,
	}
	evaluateSiteHealthAlert(config, recovery)
	assertNotificationCount(t, db, 2)
	evaluateSiteHealthAlert(config, recovery)
	assertNotificationCount(t, db, 2)

	// The transition state lives in the injected store, not the controller
	// database.
	state, found, err := store.Get(context.Background(), config.SiteKey)
	if err != nil {
		t.Fatalf("failed to load health alert state: %v", err)
	}
	if !found || state == nil {
		t.Fatalf("expected a stored health alert state")
	}
	if state.ConsecutiveFailures != 0 || state.FailureNotified || state.LastNotifiedAt != nil {
		t.Fatalf("expected a recovered state, got %+v", state)
	}
	if state.LastStatus != StatusOnline {
		t.Fatalf("expected last status %q, got %q", StatusOnline, state.LastStatus)
	}

	var notifications []model.Notification
	if err := db.Order("id asc").Find(&notifications).Error; err != nil {
		t.Fatalf("failed to load notifications: %v", err)
	}
	if notifications[0].Type != model.NotificationWarning || notifications[1].Type != model.NotificationSuccess {
		t.Fatalf("expected warning then recovery notifications, got %v then %v", notifications[0].Type, notifications[1].Type)
	}
	if notifications[1].Title != "Site Health Check Recovered" {
		t.Fatalf("expected recovery notification title, got %q", notifications[1].Title)
	}
}

func TestSiteHealthAlertConcurrentFailuresNotifyOnce(t *testing.T) {
	db, cleanup := setupSiteHealthAlertTest(t)
	defer cleanup()

	config := &model.SiteConfig{
		SiteKey:  "concurrent.conf|https://example.com:443",
		SiteName: "concurrent.conf",
		HealthCheckAlert: &model.SiteHealthAlertConfig{
			Enabled:          true,
			StatusCodes:      []int{httpStatusBadGateway},
			FailureThreshold: 1,
			CooldownSeconds:  900,
		},
	}
	failure := &SiteInfo{
		Status:                      StatusError,
		StatusCode:                  httpStatusBadGateway,
		Error:                       "Unexpected status code: 502",
		EffectiveHealthCheckEnabled: true,
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			evaluateSiteHealthAlert(config, failure)
		}()
	}
	wg.Wait()
	assertNotificationCount(t, db, 1)
}

// failingSiteHealthAlertStore reports a load error, which the alert evaluation
// must log and return on instead of notifying or saving.
type failingSiteHealthAlertStore struct {
	getErr  error
	saveErr error
	saves   int
}

func (s *failingSiteHealthAlertStore) Get(context.Context, string) (*model.SiteHealthAlertState, bool, error) {
	return nil, false, s.getErr
}

func (s *failingSiteHealthAlertStore) Save(context.Context, *model.SiteHealthAlertState) error {
	s.saves++
	return s.saveErr
}

func TestSiteHealthAlertStoreErrorIsLoggedAndSkipped(t *testing.T) {
	db, cleanup := setupSiteHealthAlertTest(t)
	defer cleanup()

	store := &failingSiteHealthAlertStore{getErr: errors.New("node module is unavailable")}
	restoreStore := setSiteHealthAlertStore(store)
	defer restoreStore()

	config := &model.SiteConfig{
		SiteKey:  "unavailable.conf|https://example.com:443",
		SiteName: "unavailable.conf",
		HealthCheckAlert: &model.SiteHealthAlertConfig{
			Enabled:          true,
			StatusCodes:      []int{httpStatusBadGateway},
			FailureThreshold: 1,
			CooldownSeconds:  900,
		},
	}
	failure := &SiteInfo{
		Status:                      StatusOffline,
		StatusCode:                  httpStatusBadGateway,
		Error:                       "Unexpected status code: 502",
		EffectiveHealthCheckEnabled: true,
	}

	evaluateSiteHealthAlert(config, failure)
	assertNotificationCount(t, db, 0)
	if store.saves != 0 {
		t.Fatalf("expected no save after a load error, got %d", store.saves)
	}
}

func setupSiteHealthAlertTest(t *testing.T) (*gorm.DB, func()) {
	t.Helper()
	originalDB := model.UseDB()
	originalNotification := query.Notification
	originalExternalNotify := query.ExternalNotify

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	if err := db.AutoMigrate(&model.Notification{}, &model.ExternalNotify{}); err != nil {
		t.Fatalf("failed to migrate test database: %v", err)
	}
	model.Use(db)
	testQuery := query.Use(db)
	query.Notification = &testQuery.Notification
	query.ExternalNotify = &testQuery.ExternalNotify

	restoreStore := setSiteHealthAlertStore(newMemorySiteHealthAlertStore())

	return db, func() {
		restoreStore()
		model.Use(originalDB)
		query.Notification = originalNotification
		query.ExternalNotify = originalExternalNotify
	}
}

const httpStatusBadGateway = 502

func assertNotificationCount(t *testing.T, db *gorm.DB, want int64) {
	t.Helper()
	var count int64
	if err := db.Model(&model.Notification{}).Count(&count).Error; err != nil {
		t.Fatalf("failed to count notifications: %v", err)
	}
	if count != want {
		t.Fatalf("expected %d notifications, got %d", want, count)
	}
}
