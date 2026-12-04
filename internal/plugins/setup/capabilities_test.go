package setup_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/plugins/setup"
	"github.com/regb/workitem/internal/repofiles"
)

func TestSetupRequiresSlotCapabilities(t *testing.T) {
	_, err := setup.New().SetupCheckout(t.Context(), plugin.SetupRequest{Log: &bytes.Buffer{}}, map[string]any{"run": "echo unsafe"})
	if err == nil || !strings.Contains(err.Error(), "capabilities") {
		t.Fatal(err)
	}
}

func TestUploadFailureCleansStagingAfterCancellation(t *testing.T) {
	store, _ := repository(t, "", "")
	source := t.TempDir()
	if _, err := repofiles.Put(source, "nested/private", []byte("secret")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log bytes.Buffer
	cleaned := false
	request := plugin.SetupRequest{
		RepositoryRoot: store, FilesDir: source, Log: &log,
		Exec: func(ctx context.Context, req contract.ExecRequest) (int, error) {
			switch req.Argv[0] {
			case "mkdir":
				if !strings.HasPrefix(req.Argv[len(req.Argv)-1], ".wi-setup-files-") {
					t.Fatal(req.Argv)
				}
			case "rm":
				if err := ctx.Err(); err != nil {
					t.Fatalf("cleanup inherited cancellation: %v", err)
				}
				cleaned = true
			default:
				t.Fatalf("setup ran after upload failed: %v", req.Argv)
			}
			return 0, nil
		},
		Put: func(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
			if !strings.HasSuffix(path, "/nested/private") || string(data) != "secret" || mode != 0o600 {
				t.Fatal(path, string(data), mode)
			}
			cancel()
			return context.Canceled
		},
	}
	_, err := setup.New().SetupCheckout(ctx, request, map[string]any{"run": "echo unsafe"})
	if !errors.Is(err, context.Canceled) || !cleaned {
		t.Fatal(err, cleaned)
	}
}
