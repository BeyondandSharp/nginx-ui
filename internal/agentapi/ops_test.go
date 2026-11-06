package agentapi

import (
	"os"
	"strings"
	"testing"
)

func TestFileOpValidate(t *testing.T) {
	tests := []struct {
		name    string
		op      FileOp
		wantErr string
	}{
		{
			name: "write",
			op:   FileOp{Type: OpWrite, Path: "/etc/nginx/nginx.conf", Content: "worker_processes 1;"},
		},
		{
			name: "delete with missing ok",
			op:   FileOp{Type: OpDelete, Path: "/etc/nginx/conf.d/old.conf", MissingOK: true},
		},
		{
			name: "symlink",
			op:   FileOp{Type: OpSymlink, Path: "/etc/nginx/sites-enabled/a", Target: "/etc/nginx/sites-available/a"},
		},
		{
			name: "rename",
			op:   FileOp{Type: OpRename, From: "/etc/nginx/a.conf", To: "/etc/nginx/b.conf"},
		},
		{
			name:    "relative path",
			op:      FileOp{Type: OpWrite, Path: "etc/nginx/nginx.conf"},
			wantErr: "must be absolute",
		},
		{
			name:    "unknown type",
			op:      FileOp{Type: "chmod", Path: "/etc/nginx/nginx.conf"},
			wantErr: "unsupported operation type",
		},
		{
			name:    "symlink without target",
			op:      FileOp{Type: OpSymlink, Path: "/etc/nginx/sites-enabled/a"},
			wantErr: "symlink target is required",
		},
		{
			name:    "overflowing mode",
			op:      FileOp{Type: OpWrite, Path: "/etc/nginx/nginx.conf", Mode: "07777"},
			wantErr: "invalid file mode",
		},
		{
			name:    "invalid expected hash",
			op:      FileOp{Type: OpWrite, Path: "/etc/nginx/nginx.conf", ExpectedSHA256: "abcd"},
			wantErr: "invalid expected sha256",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.op.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestApplyRequestValidate(t *testing.T) {
	valid := &ApplyRequest{
		Ops: []FileOp{
			{Type: OpWrite, Path: "/etc/nginx/nginx.conf", Content: "worker_processes 1;"},
			{Type: OpSymlink, Path: "/etc/nginx/sites-enabled/a", Target: "/etc/nginx/sites-available/a"},
		},
		Nginx: NginxApplyOptions{Test: true, Reload: true},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}

	empty := &ApplyRequest{}
	if err := empty.Validate(); err == nil {
		t.Fatal("empty request accepted")
	}

	controlOnly := &ApplyRequest{Nginx: NginxApplyOptions{Test: true}}
	if err := controlOnly.Validate(); err != nil {
		t.Fatalf("control-only request rejected: %v", err)
	}

	tooMany := &ApplyRequest{Nginx: NginxApplyOptions{Reload: true}}
	for i := 0; i <= MaxOps; i++ {
		tooMany.Ops = append(tooMany.Ops, FileOp{Type: OpDelete, Path: "/etc/nginx/nginx.conf"})
	}
	if err := tooMany.Validate(); err == nil {
		t.Fatal("oversized operation list accepted")
	}
}

func TestDecodeContent(t *testing.T) {
	utf8 := FileOp{Type: OpWrite, Path: "/a", Content: "hello"}
	content, err := utf8.DecodeContent()
	if err != nil || string(content) != "hello" {
		t.Fatalf("utf8 decode = %q, %v", content, err)
	}

	encoded := FileOp{Type: OpWrite, Path: "/a", Content: "aGVsbG8=", Encoding: "base64"}
	content, err = encoded.DecodeContent()
	if err != nil || string(content) != "hello" {
		t.Fatalf("base64 decode = %q, %v", content, err)
	}

	bad := FileOp{Type: OpWrite, Path: "/a", Content: "aGVsbG8=", Encoding: "hex"}
	if _, err := bad.DecodeContent(); err == nil {
		t.Fatal("unsupported encoding accepted")
	}
}

func TestModeBits(t *testing.T) {
	cases := []struct {
		mode string
		want os.FileMode
	}{
		{"", 0o644},
		{"0600", 0o600},
		{"600", 0o600},
		{"0o700", 0o700},
		{"0640", 0o640},
	}
	for _, tt := range cases {
		op := FileOp{Type: OpWrite, Path: "/a", Mode: tt.mode}
		mode, err := op.ModeBits()
		if err != nil {
			t.Fatalf("mode %q: %v", tt.mode, err)
		}
		if mode.Perm() != tt.want {
			t.Fatalf("mode %q = %v, want %v", tt.mode, mode.Perm(), tt.want)
		}
	}

	dir := FileOp{Type: OpMkdir, Path: "/a"}
	mode, err := dir.ModeBits()
	if err != nil || mode.Perm() != 0o755 {
		t.Fatalf("default dir mode = %v, %v", mode, err)
	}
}

func TestTouchedPaths(t *testing.T) {
	rename := FileOp{Type: OpRename, From: "/a", To: "/b"}
	got := rename.TouchedPaths()
	if len(got) != 2 || got[0] != "/a" || got[1] != "/b" {
		t.Fatalf("rename paths = %v", got)
	}
	write := FileOp{Type: OpWrite, Path: "/a"}
	if paths := write.TouchedPaths(); len(paths) != 1 || paths[0] != "/a" {
		t.Fatalf("write paths = %v", paths)
	}
}
