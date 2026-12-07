package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// fakeBuckets is an in-memory two-bucket store.
type fakeBuckets struct {
	objs   map[string]map[string]int64 // bucket -> key -> size
	copies int
}

func (f *fakeBuckets) List(_ context.Context, b, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	for k, s := range f.objs[b] {
		if strings.HasPrefix(k, prefix) {
			out[k] = s
		}
	}
	return out, nil
}
func (f *fakeBuckets) Size(_ context.Context, b, k string) (int64, bool, error) {
	s, ok := f.objs[b][k]
	return s, ok, nil
}
func (f *fakeBuckets) Copy(_ context.Context, sb, db, k string) error {
	f.copies++
	if f.objs[db] == nil {
		f.objs[db] = map[string]int64{}
	}
	f.objs[db][k] = f.objs[sb][k]
	return nil
}

func newFakeBuckets() *fakeBuckets {
	return &fakeBuckets{objs: map[string]map[string]int64{
		"pub": {"exports/u1/a.mp3": 10, "exports/u1/b.mp3": 20, "stems/u1/s.wav": 5},
		"prv": {},
	}}
}

func runExports(t *testing.T, st *fakeBuckets, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(context.Background(), append([]string{"exports"}, args...), &deps{buckets: st, privateBucket: "prv"}, &out)
	return code, out.String()
}

func TestExports_CopiesMissing(t *testing.T) {
	st := newFakeBuckets()
	st.objs["prv"]["exports/u1/a.mp3"] = 10
	code, out := runExports(t, st, "--from-bucket", "pub")
	if code != exitOK || !strings.Contains(out, "exports: copied 1, already present 1, failed 0") {
		t.Fatalf("code %d out %q", code, out)
	}
	if st.objs["prv"]["exports/u1/b.mp3"] != 20 || st.copies != 1 {
		t.Errorf("destination %v copies %d", st.objs["prv"], st.copies)
	}
	if len(st.objs["pub"]) != 3 {
		t.Errorf("source changed: %v", st.objs["pub"])
	}
	// Idempotent re-run.
	code, out = runExports(t, st, "--from-bucket", "pub")
	if code != exitOK || !strings.Contains(out, "copied 0, already present 2, failed 0") {
		t.Errorf("re-run: code %d out %q", code, out)
	}
}

func TestExports_DryRunChangesNothing(t *testing.T) {
	st := newFakeBuckets()
	code, out := runExports(t, st, "--from-bucket", "pub", "--dry-run")
	if code != exitOK || !strings.Contains(out, "would copy 2, already present 0, failed 0") {
		t.Fatalf("code %d out %q", code, out)
	}
	if st.copies != 0 || len(st.objs["prv"]) != 0 {
		t.Errorf("dry run changed state: copies %d dst %v", st.copies, st.objs["prv"])
	}
}

func TestExports_SizeMismatchFails(t *testing.T) {
	st := newFakeBuckets()
	st.objs["prv"]["exports/u1/a.mp3"] = 99
	code, out := runExports(t, st, "--from-bucket", "pub")
	if code != exitFailure || !strings.Contains(out, "copied 1, already present 0, failed 1") {
		t.Fatalf("code %d out %q", code, out)
	}
	if st.objs["prv"]["exports/u1/a.mp3"] != 99 {
		t.Errorf("mismatching destination was overwritten")
	}
}

func TestExports_IgnoresOtherPrefixes(t *testing.T) {
	st := newFakeBuckets()
	runExports(t, st, "--from-bucket", "pub")
	if _, ok := st.objs["prv"]["stems/u1/s.wav"]; ok {
		t.Errorf("stems/ was copied: %v", st.objs["prv"])
	}
}

func TestExports_FromBucketRequired(t *testing.T) {
	for _, args := range [][]string{{}, {"--from-bucket", ""}} {
		st := newFakeBuckets()
		code, out := runExports(t, st, args...)
		if code != exitUsage || !strings.Contains(out, "--from-bucket") || st.copies != 0 {
			t.Errorf("args %v: code %d out %q", args, code, out)
		}
	}
}

func TestExports_RefusesEmptyOrSameBucket(t *testing.T) {
	for name, private := range map[string]string{"empty": "", "same": "pub"} {
		st := newFakeBuckets()
		var out bytes.Buffer
		code := run(context.Background(), []string{"exports", "--from-bucket", "pub"}, &deps{buckets: st, privateBucket: private}, &out)
		if code != exitUsage || st.copies != 0 || !strings.Contains(out.String(), "refusing") {
			t.Errorf("%s: code %d copies %d out %q", name, code, st.copies, out.String())
		}
	}
}

func TestCopySource_EscapesEachSegment(t *testing.T) {
	got := copySource("pub", "exports/u 1/my song+v2.mp3")
	want := "pub/exports/u%201/my%20song+v2.mp3"
	if got != want {
		t.Errorf("copySource = %q, want %q", got, want)
	}
}
