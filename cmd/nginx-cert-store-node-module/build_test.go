//go:build linux

package main

import (
	"debug/elf"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	moduleArtifactOnce sync.Once
	moduleArtifactPath string
	moduleArtifactErr  error
)

// buildModuleArtifact compiles the module once per test binary with CGO
// disabled, mirroring the release build of the node artifact.
func buildModuleArtifact(t *testing.T) string {
	t.Helper()
	moduleArtifactOnce.Do(func() {
		directory, err := os.MkdirTemp("", "nginx-cert-store-node-module-")
		if err != nil {
			moduleArtifactErr = err
			return
		}
		binary := filepath.Join(directory, "nginx-cert-store-node-module")
		command := exec.Command("go", "build", "-trimpath", "-o", binary, ".")
		command.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0", "GOFLAGS=")
		output, err := command.CombinedOutput()
		if err != nil {
			moduleArtifactErr = &buildError{err: err, output: string(output)}
			return
		}
		moduleArtifactPath = binary
	})
	if moduleArtifactErr != nil {
		t.Fatalf("build CGO-free module: %v", moduleArtifactErr)
	}
	return moduleArtifactPath
}

// buildError reports the compiler output with the failure.
type buildError struct {
	err    error
	output string
}

// Error implements error.
func (e *buildError) Error() string {
	return e.err.Error() + "\n" + e.output
}

// Unwrap exposes the underlying build failure.
func (e *buildError) Unwrap() error { return e.err }

// TestModuleBuildsCGOFree proves the certificate node artifact builds with
// CGO_ENABLED=0 and is statically linked, so it can run on a node host without
// a libc-compatible toolchain.
func TestModuleBuildsCGOFree(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping static build check in short mode")
	}
	binary := buildModuleArtifact(t)
	artifact, err := elf.Open(binary)
	if err != nil {
		t.Fatalf("open artifact: %v", err)
	}
	defer artifact.Close()
	for _, program := range artifact.Progs {
		if program.Type == elf.PT_INTERP {
			t.Fatalf("module artifact is dynamically linked (PT_INTERP present)")
		}
	}
	if artifact.Type != elf.ET_EXEC {
		t.Fatalf("module artifact ELF type = %v, want ET_EXEC", artifact.Type)
	}
	if filepath.Base(binary) != "nginx-cert-store-node-module" {
		t.Fatalf("unexpected artifact name %q", filepath.Base(binary))
	}
}
