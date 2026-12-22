package mediamanagement_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beacon-stack/prism/internal/core/mediamanagement"
	"github.com/beacon-stack/prism/internal/testutil"
)

// A newly chosen recycle bin folder is made when it is not there. One
// Prism cannot make or write to is turned down when it is saved, with
// the reason, and the setting is left as it was.
func TestUpdate_RecycleBinFolderMustBeUsable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	ctx := context.Background()
	svc := mediamanagement.NewService(testutil.NewTestDB(t))
	st, err := svc.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// A folder nobody may write in, as a share's top folder often is.
	locked := t.TempDir()
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	var invalid *mediamanagement.ValidationError
	st.RecycleBinPath = filepath.Join(locked, "recycle-bin")
	if _, err := svc.Update(ctx, st); !errors.As(err, &invalid) || !strings.Contains(invalid.Msg, "cannot make") || !strings.Contains(invalid.Msg, "permission denied") {
		t.Errorf("folder that cannot be made: err = %v; want it turned down with the reason", err)
	}
	st.RecycleBinPath = locked
	if _, err := svc.Update(ctx, st); !errors.As(err, &invalid) || !strings.Contains(invalid.Msg, "cannot write to") {
		t.Errorf("folder that cannot be written: err = %v; want it turned down", err)
	}
	if got, _ := svc.Get(ctx); got.RecycleBinPath != "" {
		t.Errorf("saved %q; want the setting left empty", got.RecycleBinPath)
	}

	// A folder that can be made is made, and left empty.
	bin := filepath.Join(t.TempDir(), "a", "recycle-bin")
	st.RecycleBinPath = bin
	if _, err := svc.Update(ctx, st); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(bin); err != nil || len(entries) != 0 {
		t.Errorf("the folder was not made, or the write check left a file: %v %v", entries, err)
	}

	// Once saved, the folder is not tried again: a share that is away
	// must not block saving another setting.
	if err := os.RemoveAll(filepath.Dir(bin)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(filepath.Dir(bin)), 0o555); err != nil {
		t.Fatal(err)
	}
	st.RecycleBinCleanupDays = 30
	if got, err := svc.Update(ctx, st); err != nil || got.RecycleBinCleanupDays != 30 {
		t.Errorf("saving another setting with the folder away: %v", err)
	}
}
