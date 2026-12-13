package v1

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/removal"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// regrabFake records which way a removed file was downloaded again.
type regrabFake struct {
	file     removal.RemovedFile
	results  []indexer.SearchResult
	findErr  error
	grabbed  []grabReleaseBody
	searched int
}

func (f *regrabFake) deps() regrabDeps {
	return regrabDeps{
		removed: func(context.Context, string) (removal.RemovedFile, error) { return f.file, nil },
		releases: func(context.Context, string) ([]indexer.SearchResult, error) {
			return f.results, f.findErr
		},
		grab: func(_ context.Context, _ string, b grabReleaseBody) (*grabHistoryBody, error) {
			f.grabbed = append(f.grabbed, b)
			return &grabHistoryBody{ReleaseTitle: b.Title}, nil
		},
		search: func(context.Context, string) (*autosearch.Result, error) {
			f.searched++
			return &autosearch.Result{Status: autosearch.StatusGrabbed, Grab: &autosearch.GrabInfo{ReleaseTitle: "Best.Other.Release"}}, nil
		},
	}
}

func result(guid, hash, title string) indexer.SearchResult {
	return indexer.SearchResult{Release: plugin.Release{GUID: guid, InfoHash: hash, Title: title, Protocol: plugin.ProtocolTorrent, DownloadURL: "magnet:?" + guid}, IndexerID: "idx"}
}

func TestRegrab_SameReleaseByGUID(t *testing.T) {
	f := &regrabFake{
		file:    removal.RemovedFile{MovieID: "m1", Release: removal.Release{GUID: "g2", Protocol: "torrent"}},
		results: []indexer.SearchResult{result("g1", "", "Other"), result("g2", "", "Heat.1995.1080p")},
	}
	got, err := regrab(context.Background(), f.deps(), "rf")
	if err != nil {
		t.Fatal(err)
	}
	if !got.SameRelease || got.ReleaseTitle != "Heat.1995.1080p" || f.searched != 0 {
		t.Errorf("result = %+v, searched %d; want the same release grabbed", got, f.searched)
	}
	if len(f.grabbed) != 1 || f.grabbed[0].GUID != "g2" || f.grabbed[0].DownloadURL != "magnet:?g2" || f.grabbed[0].IndexerID != "idx" {
		t.Errorf("grabbed %+v", f.grabbed)
	}
}

// An indexer may list the same torrent under another GUID.
func TestRegrab_SameTorrentByInfoHash(t *testing.T) {
	f := &regrabFake{
		file:    removal.RemovedFile{MovieID: "m1", Release: removal.Release{GUID: "old-guid", Protocol: "torrent", ClientItemID: "ABCDEF"}},
		results: []indexer.SearchResult{result("new-guid", "abcdef", "Heat.1995.1080p")},
	}
	got, err := regrab(context.Background(), f.deps(), "rf")
	if err != nil || !got.SameRelease || len(f.grabbed) != 1 || f.grabbed[0].GUID != "new-guid" {
		t.Fatalf("result = %+v, %v, grabbed %+v", got, err, f.grabbed)
	}
}

func TestRegrab_SearchesWhenTheReleaseIsGoneOrUnknown(t *testing.T) {
	for name, f := range map[string]*regrabFake{
		"no longer listed": {
			file:    removal.RemovedFile{MovieID: "m1", Release: removal.Release{GUID: "g9", Protocol: "torrent"}},
			results: []indexer.SearchResult{result("g1", "", "Other")},
		},
		"indexers failed": {
			file:    removal.RemovedFile{MovieID: "m1", Release: removal.Release{GUID: "g9"}},
			findErr: errors.New("all indexers failed"),
		},
		"release unknown": {file: removal.RemovedFile{MovieID: "m1"}},
	} {
		got, err := regrab(context.Background(), f.deps(), "rf")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.SameRelease || f.searched != 1 || len(f.grabbed) != 0 || got.ReleaseTitle != "Best.Other.Release" || !strings.Contains(got.Reason, "searched") {
			t.Errorf("%s: result = %+v, searched %d, grabbed %d; want a search", name, got, f.searched, len(f.grabbed))
		}
	}
}

func TestRegrab_MovieGone(t *testing.T) {
	f := &regrabFake{file: removal.RemovedFile{Release: removal.Release{GUID: "g"}}}
	if _, err := regrab(context.Background(), f.deps(), "rf"); err == nil || !strings.Contains(err.Error(), "no longer in Prism") {
		t.Fatalf("err = %v; want the movie to be gone", err)
	}
	if f.searched != 0 || len(f.grabbed) != 0 {
		t.Error("something was grabbed for a movie that is gone")
	}
}
