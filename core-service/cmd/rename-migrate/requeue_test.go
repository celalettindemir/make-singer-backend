package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"

	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/internal/worker"
)

func requeueEnv(t *testing.T) (*asynq.Inspector, *asynq.Client, *deps) {
	t.Helper()
	mr := miniredis.RunT(t)
	opt := asynq.RedisClientOpt{Addr: mr.Addr()}
	in := asynq.NewInspector(opt)
	c := asynq.NewClient(opt)
	t.Cleanup(func() { in.Close(); c.Close() })
	return in, c, &deps{inspector: in, enqueuer: c}
}

func TestRenameMigrate_RequeueMovesScheduledDeleteFiles(t *testing.T) {
	in, c, d := requeueEnv(t)
	ctx := context.Background()
	at := time.Now().Add(23 * time.Hour).Truncate(time.Second)
	legacy := asynq.NewTask("sosyal:dosya-sil", []byte(`{"yayinId":"p1"}`))                      // legacy-names:ignore
	info, err := c.Enqueue(legacy, asynq.Queue("bakim"), asynq.ProcessAt(at), asynq.MaxRetry(7)) // legacy-names:ignore
	if err != nil {
		t.Fatal(err)
	}
	// A boot task the new release queues itself: dropped.
	if _, err := c.Enqueue(asynq.NewTask("uretim:redis-aktar", nil), asynq.Queue("bakim"), asynq.ProcessIn(20*time.Minute)); err != nil { // legacy-names:ignore
		t.Fatal(err)
	}

	// --dry-run changes nothing.
	var out bytes.Buffer
	if code := run(ctx, []string{"requeue", "--dry-run"}, d, &out); code != exitOK {
		t.Fatalf("dry-run exit %d\n%s", code, out.String())
	}
	if q, _ := in.GetQueueInfo("bakim"); q.Scheduled != 2 { // legacy-names:ignore
		t.Fatalf("dry-run moved tasks: scheduled=%d\n%s", q.Scheduled, out.String())
	}
	if qs, _ := in.Queues(); strings.Contains(strings.Join(qs, ","), "maintenance") {
		t.Fatalf("dry-run created the new queue: %v", qs)
	}

	out.Reset()
	if code := run(ctx, []string{"requeue"}, d, &out); code != exitOK {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "sosyal:dosya-sil: moved 1, dropped 0, already moved 0, failed 0") || // legacy-names:ignore
		!strings.Contains(out.String(), "uretim:redis-aktar: moved 0, dropped 1") { // legacy-names:ignore
		t.Errorf("counts:\n%s", out.String())
	}
	if q, _ := in.GetQueueInfo("bakim"); q.Size != 0 { // legacy-names:ignore
		t.Errorf("legacy queue still holds %d task(s)", q.Size)
	}
	moved, err := in.GetTaskInfo("maintenance", info.ID)
	if err != nil {
		t.Fatalf("moved task not found: %v", err)
	}
	if moved.Type != social.TaskTypeDeleteFiles || moved.State != asynq.TaskStateScheduled || !moved.NextProcessAt.Equal(at) || moved.MaxRetry != 7 {
		t.Errorf("moved task = type %s state %v at %v retry %d", moved.Type, moved.State, moved.NextProcessAt, moved.MaxRetry)
	}
	var p social.TaskPayload
	if err := json.Unmarshal(moved.Payload, &p); err != nil || p.PublicationID != "p1" {
		t.Errorf("payload %s -> %+v, %v", moved.Payload, p, err)
	}

	// A re-run is a no-op and check-queues passes.
	out.Reset()
	if code := run(ctx, []string{"requeue"}, d, &out); code != exitOK {
		t.Fatalf("re-run exit %d\n%s", code, out.String())
	}
	if q, _ := in.GetQueueInfo("maintenance"); q.Scheduled != 1 {
		t.Errorf("re-run changed the new queue: scheduled=%d", q.Scheduled)
	}
	out.Reset()
	if code := run(ctx, []string{"check-queues"}, d, &out); code != exitOK {
		t.Errorf("check-queues after requeue: exit %d\n%s", code, out.String())
	}
}

func TestRenameMigrate_RequeueTaskIDConflictCountsAsMoved(t *testing.T) {
	in, c, d := requeueEnv(t)
	info, err := c.Enqueue(asynq.NewTask("hesap:temizle", []byte(`{"userId":"u1"}`)), asynq.Queue("bakim")) // legacy-names:ignore
	if err != nil {
		t.Fatal(err)
	}
	// Crash after the enqueue, before the delete: the new task exists.
	if _, err := c.Enqueue(asynq.NewTask(service.TaskTypeAccountCleanup, []byte(`{"userId":"u1"}`)), asynq.Queue("maintenance"), asynq.TaskID(info.ID)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run(context.Background(), []string{"requeue"}, d, &out); code != exitOK {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "moved 0, dropped 0, already moved 1, failed 0") {
		t.Errorf("counts:\n%s", out.String())
	}
	if q, _ := in.GetQueueInfo("bakim"); q.Size != 0 { // legacy-names:ignore
		t.Errorf("old task not deleted")
	}
	if q, _ := in.GetQueueInfo("maintenance"); q.Pending != 1 {
		t.Errorf("maintenance pending = %d, want 1", q.Pending)
	}
}

func TestRenameMigrate_RequeueUnknownFailsAndLeavesTask(t *testing.T) {
	in, c, d := requeueEnv(t)
	if _, err := c.Enqueue(asynq.NewTask("sosyal:bilinmeyen", []byte(`{}`)), asynq.Queue("sosyal")); err != nil { // legacy-names:ignore
		t.Fatal(err)
	}
	if _, err := c.Enqueue(asynq.NewTask("soz:yaz", []byte(`{"jobId":"j1","fazla":1}`)), asynq.Queue("soz")); err != nil { // legacy-names:ignore
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run(context.Background(), []string{"requeue"}, d, &out); code != exitFailure {
		t.Fatalf("exit %d, want 1\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "unknown legacy task type") || !strings.Contains(out.String(), `unknown payload key "fazla"`) { // legacy-names:ignore
		t.Errorf("errors not reported:\n%s", out.String())
	}
	for _, q := range []string{"sosyal", "soz"} { // legacy-names:ignore
		if info, _ := in.GetQueueInfo(q); info.Pending != 1 {
			t.Errorf("queue %s pending = %d, want the task left in place", q, info.Pending)
		}
	}
}

// The legacy map's targets must be the types and queues the server consumes.
func TestLegacyTaskTypes_TargetsAreCurrent(t *testing.T) {
	queues := map[string]string{
		social.TaskTypePrepare:              social.QueueSocial,
		social.TaskTypeDeleteFiles:          worker.QueueMaintenance,
		credit.TaskTypeNotification:         credit.QueueCredit,
		service.TaskTypeAccountCleanup:      worker.QueueMaintenance,
		service.TaskTypeImport:              service.ImportQueue,
		service.TaskTypeImportSourceCleanup: worker.QueueMaintenance,
		service.TaskTypeLyrics:              service.LyricsQueue,
		worker.TaskTypePush:                 worker.PushQueue,
	}
	seen := map[string]bool{}
	for legacy, spec := range jobs.LegacyTaskTypes {
		if spec.Drop {
			continue
		}
		want, ok := queues[spec.Type]
		if !ok || spec.Queue != want {
			t.Errorf("%s -> %s on %s; want a current type on %q", legacy, spec.Type, spec.Queue, want)
		}
		seen[spec.Type] = true
	}
	if len(seen) != len(queues) {
		t.Errorf("moved types %v, want all of %v", seen, queues)
	}
}
