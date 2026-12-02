package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"github.com/makeasinger/api/internal/jobs"
)

// checkQueues reports the tasks still waiting in each legacy asynq queue
// (pending, scheduled, retry, active) and returns true when all are empty.
// A queue that does not exist counts as empty.
func checkQueues(in *asynq.Inspector, out io.Writer) (bool, error) {
	existing, err := in.Queues()
	if err != nil {
		return false, fmt.Errorf("list queues: %w", err)
	}
	exists := map[string]bool{}
	for _, q := range existing {
		exists[q] = true
	}
	empty := true
	for _, q := range jobs.LegacyQueues {
		if !exists[q] {
			fmt.Fprintf(out, "queue %s: absent\n", q)
			continue
		}
		info, err := in.GetQueueInfo(q)
		if err != nil {
			return false, fmt.Errorf("queue %s: %w", q, err)
		}
		total := info.Pending + info.Scheduled + info.Retry + info.Active
		fmt.Fprintf(out, "queue %s: pending=%d scheduled=%d retry=%d active=%d\n",
			q, info.Pending, info.Scheduled, info.Retry, info.Active)
		if total > 0 {
			empty = false
		}
		if info.Archived > 0 || info.Aggregating > 0 {
			fmt.Fprintf(out, "WARNING: queue %s also holds archived=%d aggregating=%d (not blocking)\n", q, info.Archived, info.Aggregating)
		}
	}
	if !empty {
		fmt.Fprintln(out, "REFUSED: legacy queues still hold tasks; let them drain or re-enqueue them under the new task types")
	}
	return empty, nil
}

// migrateRedis moves the durable keys from the legacy prefixes to the new
// ones (or back with reverse). RENAMENX keeps the TTL and never overwrites:
// when the destination already exists the key is left alone and reported.
// Re-running finds nothing left to move.
func migrateRedis(ctx context.Context, rdb *redis.Client, reverse, dryRun bool, out io.Writer) error {
	pairs := make([][2]string, 0, len(jobs.LegacyRedisPrefixes))
	for legacy, current := range jobs.LegacyRedisPrefixes {
		if reverse {
			pairs = append(pairs, [2]string{current, legacy})
		} else {
			pairs = append(pairs, [2]string{legacy, current})
		}
	}
	failures := 0
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })

	for _, p := range pairs {
		from, to := p[0], p[1]
		var keys []string
		iter := rdb.Scan(ctx, 0, from+"*", 500).Iterator()
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		if err := iter.Err(); err != nil {
			return fmt.Errorf("scan %s*: %w", from, err)
		}
		moved, conflicts := 0, 0
		for _, k := range keys {
			dst := to + strings.TrimPrefix(k, from)
			if dryRun {
				if n, err := rdb.Exists(ctx, dst).Result(); err != nil {
					return fmt.Errorf("exists %s: %w", dst, err)
				} else if n > 0 {
					conflicts++
				} else {
					moved++
				}
				continue
			}
			ok, err := rdb.RenameNX(ctx, k, dst).Result()
			switch {
			case err != nil && strings.Contains(err.Error(), "no such key"):
				// Expired or moved between SCAN and RENAME.
			case err != nil:
				return fmt.Errorf("rename %s: %w", k, err)
			case ok:
				moved++
			default:
				conflicts++
			}
		}
		verb := "moved"
		if dryRun {
			verb = "would move"
		}
		fmt.Fprintf(out, "%s* -> %s*: %s %d, destination already exists %d\n", from, to, verb, moved, conflicts)
		failures += conflicts
	}
	if failures > 0 {
		fmt.Fprintf(out, "WARNING: %d key(s) left in place because the destination already exists\n", failures)
	}
	return nil
}
