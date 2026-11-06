package nodemodule

import (
	"context"
	"errors"
	"testing"
)

type fakeRunner struct {
	ensured []string
	action  string
	payload []byte
}

func (f *fakeRunner) Ensure(_ context.Context, name string) error {
	f.ensured = append(f.ensured, name)
	return nil
}

func (f *fakeRunner) Run(_ context.Context, _ string, action string, _ map[string]any) ([]byte, error) {
	f.action = action
	return f.payload, nil
}

func TestLocalDispatch(t *testing.T) {
	runner := &fakeRunner{payload: []byte(`{"ok":true,"output":"done"}`)}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })

	var out struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	}
	if err := RunInto(context.Background(), nil, nil, "nginx-control", "test", nil, &out); err != nil {
		t.Fatal(err)
	}
	if len(runner.ensured) != 1 || runner.ensured[0] != "nginx-control" {
		t.Fatalf("unexpected ensure calls %v", runner.ensured)
	}
	if runner.action != "test" || !out.OK || out.Output != "done" {
		t.Fatalf("unexpected dispatch result %+v", out)
	}
}

func TestEnsureWithoutLocalRunner(t *testing.T) {
	SetLocal(nil)
	if err := Ensure(context.Background(), nil, nil, "nginx-control"); err == nil {
		t.Fatal("expected an error without a local runner")
	}
}

func TestRunIntoRejectsInvalidJSON(t *testing.T) {
	SetLocal(&fakeRunner{payload: []byte("not-json")})
	t.Cleanup(func() { SetLocal(nil) })
	var out map[string]any
	if err := RunInto(context.Background(), nil, nil, "nginx-control", "test", nil, &out); err == nil {
		t.Fatal("expected a decode error")
	}
}

func TestRunIntoPropagatesRunnerError(t *testing.T) {
	SetLocal(errorRunner{})
	t.Cleanup(func() { SetLocal(nil) })
	var out map[string]any
	if err := RunInto(context.Background(), nil, nil, "nginx-control", "test", nil, &out); err == nil {
		t.Fatal("expected a runner error")
	}
}

type errorRunner struct{}

func (errorRunner) Ensure(context.Context, string) error { return nil }
func (errorRunner) Run(context.Context, string, string, map[string]any) ([]byte, error) {
	return nil, errors.New("boom")
}
