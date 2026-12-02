package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/internal/worker"
)

const legacyNamesFile = "../../../../make-singer-doc-16/native/tools/legacy-names.txt"

// registeredTaskNames lists every asynq task type and queue the server
// registers (the mux list in main.go plus the queue weight map).
func registeredTaskNames() []string {
	names := []string{
		service.TaskTypeImport, service.TaskTypeImportSourceCleanup, service.ImportQueue,
		service.TaskTypeLyrics, service.LyricsQueue,
		service.TaskTypeAccountCleanup, service.TaskTypeRender, service.TaskTypeMaster,
		worker.TaskTypePush, worker.PushQueue,
		worker.TaskTypeJobsSweep, worker.TaskTypeLyricsStale, worker.TaskTypeImportStale, worker.QueueMaintenance,
		jobs.TaskTypeRedisImport,
		social.TaskTypePrepare, social.TaskTypeDeleteFiles, social.TaskTypeSweepStale,
		social.TaskTypeModerationSweep, social.QueueSocial,
		credit.TaskTypeNotification, credit.TaskTypeRefill, credit.TaskTypeExpire, credit.QueueCredit,
	}
	for q := range asynqQueues() {
		names = append(names, q)
	}
	for _, e := range scheduleEntries(allSchedulesConfig()) {
		names = append(names, e.task.Type())
	}
	return names
}

func TestTaskNames_English(t *testing.T) {
	legacy := map[string]bool{}
	var prefixes []string
	for _, n := range jobs.LegacyQueues {
		legacy[n] = true
		prefixes = append(prefixes, n+":")
	}
	if raw, err := os.ReadFile(legacyNamesFile); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimPrefix(strings.TrimSpace(line), "~")
			switch {
			case line == "" || strings.HasPrefix(line, "#"):
			case strings.HasSuffix(line, "*"):
				prefixes = append(prefixes, strings.TrimSuffix(line, "*"))
			default:
				legacy[line] = true
			}
		}
	}
	names := registeredTaskNames()
	if len(names) < 20 {
		t.Fatalf("only %d names collected", len(names))
	}
	for _, n := range names {
		if legacy[n] {
			t.Errorf("task or queue name %q is a legacy name", n)
		}
		for _, p := range prefixes {
			if strings.HasPrefix(n, p) {
				t.Errorf("task or queue name %q starts with legacy prefix %q", n, p)
			}
		}
	}
}

// allSchedulesConfig enables every periodic task so scheduleEntries lists them all.
func allSchedulesConfig() *config.Config {
	cfg := &config.Config{}
	iv := time.Hour
	cfg.Social.StaleSweepInterval, cfg.Social.ModerationSweepInterval = iv, iv
	cfg.Jobs.SweepInterval, cfg.Jobs.StaleSweepInterval = iv, iv
	cfg.Import.StaleSweepInterval = iv
	cfg.Credits.RefillInterval, cfg.Credits.ExpireInterval = iv, iv
	return cfg
}
