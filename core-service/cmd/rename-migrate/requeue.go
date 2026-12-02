package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/hibiken/asynq"

	"github.com/makeasinger/api/internal/jobs"
)

// requeueCounts are the outcomes of one (queue, legacy type) pair.
type requeueCounts struct {
	moved, dropped, alreadyMoved, failed int
}

// Enqueuer is the part of asynq.Client the requeue needs.
type Enqueuer interface {
	Enqueue(task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
}

// requeue moves the pending, scheduled and retry tasks of every legacy queue
// to their English task type and queue (jobs.LegacyTaskTypes), translating
// the payload keys and keeping the remaining delay and max-retry. The new
// task reuses the old task id, so a re-run after a partial failure treats a
// task id conflict as "already moved". The old task is deleted only after
// the new one is queued. Periodic and boot tasks are dropped (deleted); the
// new release queues their twins itself. An unknown type or payload key is a
// failure and the task stays where it is. It returns the number of failures.
func requeue(in *asynq.Inspector, q Enqueuer, dryRun bool, now time.Time, out io.Writer) (int, error) {
	existing, err := in.Queues()
	if err != nil {
		return 0, fmt.Errorf("list queues: %w", err)
	}
	exists := map[string]bool{}
	for _, name := range existing {
		exists[name] = true
	}
	failures := 0
	for _, queue := range jobs.LegacyQueues {
		if !exists[queue] {
			fmt.Fprintf(out, "queue %s: absent\n", queue)
			continue
		}
		tasks, err := listWaiting(in, queue)
		if err != nil {
			return failures, fmt.Errorf("queue %s: %w", queue, err)
		}
		counts := map[string]*requeueCounts{}
		for _, t := range tasks {
			c := counts[t.Type]
			if c == nil {
				c = &requeueCounts{}
				counts[t.Type] = c
			}
			outcome, err := requeueOne(in, q, t, dryRun, now)
			if err != nil {
				fmt.Fprintf(out, "queue %s: task %s (%s): %v, left in place\n", queue, t.ID, t.Type, err)
				c.failed++
				failures++
				continue
			}
			switch outcome {
			case "moved":
				c.moved++
			case "dropped":
				c.dropped++
			case "already":
				c.alreadyMoved++
			}
		}
		types := make([]string, 0, len(counts))
		for typ := range counts {
			types = append(types, typ)
		}
		sort.Strings(types)
		prefix := ""
		if dryRun {
			prefix = "would be "
		}
		fmt.Fprintf(out, "queue %s: %d waiting task(s)\n", queue, len(tasks))
		for _, typ := range types {
			c := counts[typ]
			fmt.Fprintf(out, "  %s: %smoved %d, %sdropped %d, already moved %d, failed %d\n",
				typ, prefix, c.moved, prefix, c.dropped, c.alreadyMoved, c.failed)
		}
		if info, err := in.GetQueueInfo(queue); err == nil && info.Archived > 0 {
			fmt.Fprintf(out, "WARNING: queue %s also holds archived=%d (not moved)\n", queue, info.Archived)
		}
	}
	if failures > 0 {
		fmt.Fprintf(out, "FAILED: %d task(s) could not be moved and stay on their legacy queue\n", failures)
	}
	return failures, nil
}

// listWaiting returns every pending, scheduled and retry task of a queue.
// Active tasks are left to finish (check-queues reports them).
func listWaiting(in *asynq.Inspector, queue string) ([]*asynq.TaskInfo, error) {
	const pageSize = 500
	listers := []func(string, ...asynq.ListOption) ([]*asynq.TaskInfo, error){
		in.ListPendingTasks, in.ListScheduledTasks, in.ListRetryTasks,
	}
	var all []*asynq.TaskInfo
	for _, list := range listers {
		for page := 1; ; page++ {
			tasks, err := list(queue, asynq.PageSize(pageSize), asynq.Page(page))
			if err != nil {
				return nil, err
			}
			all = append(all, tasks...)
			if len(tasks) < pageSize {
				break
			}
		}
	}
	return all, nil
}

// requeueOne handles one task and returns "moved", "dropped" or "already".
func requeueOne(in *asynq.Inspector, q Enqueuer, t *asynq.TaskInfo, dryRun bool, now time.Time) (string, error) {
	spec, ok := jobs.LegacyTaskTypes[t.Type]
	if !ok {
		return "", errors.New("unknown legacy task type")
	}
	if spec.Drop {
		if !dryRun {
			if err := in.DeleteTask(t.Queue, t.ID); err != nil {
				return "", fmt.Errorf("delete: %w", err)
			}
		}
		return "dropped", nil
	}
	payload, err := translatePayload(t.Payload, spec.Keys)
	if err != nil {
		return "", err
	}
	if dryRun {
		return "moved", nil
	}
	opts := []asynq.Option{asynq.Queue(spec.Queue), asynq.TaskID(t.ID), asynq.MaxRetry(t.MaxRetry)}
	if t.State == asynq.TaskStateScheduled && t.NextProcessAt.After(now) {
		opts = append(opts, asynq.ProcessAt(t.NextProcessAt))
	}
	if t.Timeout > 0 {
		opts = append(opts, asynq.Timeout(t.Timeout))
	}
	if !t.Deadline.IsZero() {
		opts = append(opts, asynq.Deadline(t.Deadline))
	}
	outcome := "moved"
	if _, err := q.Enqueue(asynq.NewTask(spec.Type, payload), opts...); err != nil {
		if !errors.Is(err, asynq.ErrTaskIDConflict) {
			return "", fmt.Errorf("enqueue %s on %s: %w", spec.Type, spec.Queue, err)
		}
		outcome = "already"
	}
	if err := in.DeleteTask(t.Queue, t.ID); err != nil {
		return "", fmt.Errorf("queued on %s but the old task could not be deleted (re-run): %w", spec.Queue, err)
	}
	return outcome, nil
}

// translatePayload renames the top-level JSON keys of a legacy payload. Every
// key must be listed in keys; an unknown key is an error.
func translatePayload(raw []byte, keys map[string]string) ([]byte, error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("payload is not a JSON object: %w", err)
	}
	outMap := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		nk, ok := keys[k]
		if !ok {
			return nil, fmt.Errorf("unknown payload key %q", k)
		}
		outMap[nk] = v
	}
	return json.Marshal(outMap)
}
