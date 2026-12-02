package worker

import (
	"context"
	"log"
	"time"

	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/social"
)

const (
	removedFilesRetention  = 30 * 24 * time.Hour
	moderationLogRetention = 365 * 24 * time.Hour
	moderationSweepBatch   = 50
)

// ModerationSweepWorker handles social:sweep-moderation: it deletes the files
// of publications removed more than 30 days ago and purges moderation log
// rows older than one year. It is a periodic sweep instead of a delayed task
// because Redis does not persist to disk.
type ModerationSweepWorker struct {
	store         social.ModerationSweepStore
	prefixDeleter client.PrefixDeleter // nil: no R2, nothing is deleted
}

func NewModerationSweepWorker(store social.ModerationSweepStore, prefixDeleter client.PrefixDeleter) *ModerationSweepWorker {
	return &ModerationSweepWorker{store: store, prefixDeleter: prefixDeleter}
}

// Sweep never fails because of one publication: errors are logged and the
// publication is picked up again by the next run.
func (w *ModerationSweepWorker) Sweep(ctx context.Context, _ *asynq.Task) error {
	if w.prefixDeleter != nil {
		w.cleanFiles(ctx)
	}
	n, err := w.store.PurgeModerationLog(ctx, moderationLogRetention)
	if err != nil {
		log.Printf("Warning: moderation sweep could not purge the log: %v", err)
	} else if n > 0 {
		log.Printf("social: purged %d moderation log row(s)", n)
	}
	return nil
}

func (w *ModerationSweepWorker) cleanFiles(ctx context.Context) {
	ids, err := w.store.RemovedPublicationsDue(ctx, removedFilesRetention, moderationSweepBatch)
	if err != nil {
		log.Printf("Warning: moderation sweep could not list removed publications: %v", err)
		return
	}
	for _, id := range ids {
		prefix, err := client.SocialPrefix(id)
		if err != nil {
			log.Printf("Warning: moderation sweep skipped %s: %v", id, err)
			continue
		}
		if _, err := w.prefixDeleter.DeletePrefix(ctx, prefix); err != nil {
			log.Printf("Warning: moderation sweep could not delete the files of %s, will retry: %v", id, err)
			continue
		}
		if err := w.store.MarkFilesCleaned(ctx, id); err != nil {
			log.Printf("Warning: moderation sweep could not mark %s cleaned: %v", id, err)
		}
	}
}
