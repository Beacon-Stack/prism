package appmetrics

import (
	"testing"
	"time"
)

// A network share whose server is gone never answers. The scrape goes on
// without it, and later ones do not pile up behind it.
func TestDiskReader_HangingDisk(t *testing.T) {
	release := make(chan struct{})
	asked := make(chan string, 10)
	r := &diskReader{timeout: 500 * time.Millisecond, free: func(path string) int64 {
		asked <- path
		switch path {
		case "/hangs":
			<-release
		case "/gone":
			return -1
		}
		return 42
	}}
	defer close(release)

	got := r.read([]string{"/ok", "/gone", "/hangs"})
	if len(got) != 1 || got["/ok"] != 42 {
		t.Errorf("read = %v, want only /ok", got)
	}
	for len(asked) > 0 {
		<-asked
	}

	start := time.Now()
	got = r.read([]string{"/ok", "/hangs"})
	if len(got) != 1 || got["/ok"] != 42 {
		t.Errorf("second read = %v, want only /ok", got)
	}
	if took := time.Since(start); took > r.timeout/2 {
		t.Errorf("the second read waited %v for a disk already known to hang", took)
	}
	if len(asked) != 1 {
		t.Errorf("the second read asked %d disks, want 1", len(asked))
	}
}
