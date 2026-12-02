package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/makeasinger/api/internal/social"
)

type fakeModerationSweepStore struct {
	due      []string // ids removed more than 30 days ago and not yet cleaned
	cleaned  map[string]bool
	purged   int
	purgeAge time.Duration
	dueAge   time.Duration
	limit    int
}

func (f *fakeModerationSweepStore) RemovedPublicationsDue(_ context.Context, age time.Duration, limit int) ([]string, error) {
	f.dueAge, f.limit = age, limit
	var out []string
	for _, id := range f.due {
		if !f.cleaned[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (f *fakeModerationSweepStore) MarkFilesCleaned(_ context.Context, id string) error {
	f.cleaned[id] = true
	return nil
}

func (f *fakeModerationSweepStore) PurgeModerationLog(_ context.Context, age time.Duration) (int64, error) {
	f.purgeAge = age
	f.purged++
	return 1, nil
}

type recordingPrefixDeleter struct {
	prefixes []string
	err      error
}

func (r *recordingPrefixDeleter) DeletePrefix(_ context.Context, p string) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	r.prefixes = append(r.prefixes, p)
	return 1, nil
}

const sweepPubID = "9a1c2a9e-1b2c-4d3e-8f9a-0b1c2d3e4f5a"

func TestModerationSweep_DeletesRemovedFilesAfter30Days(t *testing.T) {
	store := &fakeModerationSweepStore{due: []string{sweepPubID}, cleaned: map[string]bool{}}
	deleter := &recordingPrefixDeleter{}
	w := NewModerationSweepWorker(store, deleter)
	if err := w.Sweep(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(deleter.prefixes) != 1 || deleter.prefixes[0] != "social/"+sweepPubID+"/" {
		t.Fatalf("prefixes = %v", deleter.prefixes)
	}
	if !store.cleaned[sweepPubID] {
		t.Fatal("publication not marked cleaned")
	}
	if store.dueAge != 30*24*time.Hour || store.limit != 50 {
		t.Fatalf("age %v limit %d", store.dueAge, store.limit)
	}
	if err := w.Sweep(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(deleter.prefixes) != 1 {
		t.Fatalf("second run deleted again: %v", deleter.prefixes)
	}
}

func TestModerationSweep_PurgesLogOlderThanOneYear(t *testing.T) {
	store := &fakeModerationSweepStore{cleaned: map[string]bool{}}
	w := NewModerationSweepWorker(store, &recordingPrefixDeleter{})
	if err := w.Sweep(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if store.purged != 1 || store.purgeAge != 365*24*time.Hour {
		t.Fatalf("purged %d age %v", store.purged, store.purgeAge)
	}
}

func TestModerationSweep_PrefixErrorRetriesNextRun(t *testing.T) {
	store := &fakeModerationSweepStore{due: []string{sweepPubID}, cleaned: map[string]bool{}}
	deleter := &recordingPrefixDeleter{err: errors.New("r2 down")}
	w := NewModerationSweepWorker(store, deleter)
	if err := w.Sweep(context.Background(), nil); err != nil {
		t.Fatalf("sweep must succeed, got %v", err)
	}
	if store.cleaned[sweepPubID] {
		t.Fatal("marked cleaned despite the prefix error")
	}
	deleter.err = nil
	if err := w.Sweep(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if !store.cleaned[sweepPubID] || len(deleter.prefixes) != 1 {
		t.Fatalf("not retried: %v", deleter.prefixes)
	}
}

var _ social.ModerationSweepStore = (*fakeModerationSweepStore)(nil)
