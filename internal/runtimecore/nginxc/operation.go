package nginxc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Restart operation states.
const (
	OperationRunning   = "running"
	OperationSucceeded = "succeeded"
	OperationFailed    = "failed"
)

// Operation is an immutable snapshot of one asynchronous control operation.
// The pointer fields are nil until the operation finishes (ExitCode may also be
// nil when the command could not be executed at all).
type Operation struct {
	ID         string
	Action     string
	State      string
	Message    string
	ExitCode   *int
	StartedAt  time.Time
	FinishedAt *time.Time
}

// Restart stops nginx, waits for it to exit, and starts it again in the
// background. It returns a new operation id immediately; use Operation to poll
// the state.
//
// Only one restart may run at a time; a concurrent call returns
// ErrOperationRunning. The operation runs on a context derived from ctx with
// cancellation removed, so returning from the caller's request does not abort
// the restart; each individual command is still bounded by CommandTimeout.
func (c *Controller) Restart(ctx context.Context) (id string, err error) {
	operationID := newOperationID()
	startedAt := time.Now()

	c.operationMu.Lock()
	if c.runningID != "" {
		c.operationMu.Unlock()
		return "", ErrOperationRunning
	}
	c.operations[operationID] = &Operation{
		ID:        operationID,
		Action:    "restart",
		State:     OperationRunning,
		StartedAt: startedAt,
	}
	c.operationID = append(c.operationID, operationID)
	c.trimOperationsLocked()
	c.runningID = operationID
	c.operationMu.Unlock()

	base := context.WithoutCancel(nonNilContext(ctx))
	go c.finishRestart(base, operationID)
	return operationID, nil
}

// Operation returns a snapshot of a recent restart operation. Unknown or
// evicted ids report false.
func (c *Controller) Operation(id string) (Operation, bool) {
	c.operationMu.Lock()
	defer c.operationMu.Unlock()

	operation, ok := c.operations[id]
	if !ok {
		return Operation{}, false
	}

	snapshot := *operation
	if operation.ExitCode != nil {
		exitCode := *operation.ExitCode
		snapshot.ExitCode = &exitCode
	}
	if operation.FinishedAt != nil {
		finishedAt := *operation.FinishedAt
		snapshot.FinishedAt = &finishedAt
	}
	return snapshot, true
}

// trimOperationsLocked evicts the oldest completed operation while the history
// is over its bound. The running operation is never evicted.
func (c *Controller) trimOperationsLocked() {
	for len(c.operationID) > maxOperations {
		oldest := c.operationID[0]
		if oldest == c.runningID {
			return
		}
		delete(c.operations, oldest)
		c.operationID = c.operationID[1:]
	}
}

// finishRestart runs the restart sequence and records its final state.
func (c *Controller) finishRestart(ctx context.Context, id string) {
	output, exitCode, runErr := c.restart(ctx)
	finishedAt := time.Now()

	state := OperationSucceeded
	var exitCodePtr *int
	if exitCode >= 0 {
		code := exitCode
		exitCodePtr = &code
	}

	message := strings.TrimSpace(output)
	if runErr != nil {
		state = OperationFailed
		if message != "" {
			message += "\n" + runErr.Error()
		} else {
			message = runErr.Error()
		}
	}
	if message == "" {
		if state == OperationSucceeded {
			message = "nginx restarted"
		} else {
			message = "nginx restart failed"
		}
	}

	c.operationMu.Lock()
	if operation, ok := c.operations[id]; ok {
		operation.State = state
		operation.Message = message
		operation.ExitCode = exitCodePtr
		operation.FinishedAt = &finishedAt
	}
	if c.runningID == id {
		c.runningID = ""
	}
	c.operationMu.Unlock()
}

// newOperationID returns a random identifier, falling back to the current
// time when the system random source is unavailable.
func newOperationID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 10)
}
