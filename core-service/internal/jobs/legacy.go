package jobs

// LegacyQueues are the asynq queues of the Turkish-named release. The
// one-time migration command (native 16) drains and removes them.
var LegacyQueues = []string{"sosyal", "bakim", "kredi", "soz", "ice-aktar", "bildirim"} // legacy-names:ignore

// LegacyRedisPrefixes maps the durable Redis key prefixes of the Turkish-named
// release to their English replacements. Short-lived keys are not migrated.
//
// Web sessions are deliberately not listed: the session cookie and the
// session record's field names were renamed too, so an old session could not
// be found or read after the move. Old sessions are expected to log out and
// their keys expire on their own TTL.
var LegacyRedisPrefixes = map[string]string{
	"kimlik:at:":      "auth:at:",      // legacy-names:ignore
	"kimlik:silindi:": "auth:deleted:", // legacy-names:ignore
}

// LegacyTask says what the one-time requeue (native 16) does with a task of a
// legacy type found on a legacy queue.
type LegacyTask struct {
	// Drop deletes the task instead of moving it. Only periodic and boot
	// tasks are dropped: the new release's scheduler (or its boot sequence)
	// queues the English twin itself, and each of them is an idempotent sweep
	// with no payload, so nothing is lost.
	Drop bool
	// Type and Queue are the English task type and queue the task moves to.
	Type  string
	Queue string
	// Keys maps every payload JSON key the legacy release wrote to its new
	// name (unchanged keys map to themselves). A key not listed is an error.
	Keys map[string]string
}

// LegacyTaskTypes covers every task type the Turkish-named release (base
// 884c453) could enqueue on a legacy queue. render:process and master:process
// kept their names and queues, so they are not here.
var LegacyTaskTypes = map[string]LegacyTask{
	// Moved: work that a user action queued and that must not be lost.
	"sosyal:hazirla":       {Type: "social:prepare", Queue: "social", Keys: map[string]string{"yayinId": "publicationId"}},                                                  // legacy-names:ignore
	"sosyal:dosya-sil":     {Type: "social:delete-files", Queue: "maintenance", Keys: map[string]string{"yayinId": "publicationId"}},                                        // legacy-names:ignore
	"kredi:bildirim":       {Type: "credit:notification", Queue: "credit", Keys: map[string]string{"store": "store", "body": "body"}},                                       // legacy-names:ignore
	"hesap:temizle":        {Type: "account:cleanup", Queue: "maintenance", Keys: map[string]string{"userId": "userId"}},                                                    // legacy-names:ignore
	"ice-aktar:isle":       {Type: "import:process", Queue: "import", Keys: map[string]string{"jobId": "jobId"}},                                                            // legacy-names:ignore
	"ice-aktar:kaynak-sil": {Type: "import:delete-source", Queue: "maintenance", Keys: map[string]string{"ownerId": "ownerId", "sourceKey": "sourceKey", "jobId": "jobId"}}, // legacy-names:ignore
	"soz:yaz":              {Type: "lyrics:generate", Queue: "lyrics", Keys: map[string]string{"jobId": "jobId"}},                                                           // legacy-names:ignore
	"bildirim:gonder":      {Type: "push:send", Queue: "push", Keys: map[string]string{"jobId": "jobId"}},                                                                   // legacy-names:ignore

	// Dropped: periodic sweeps the new scheduler queues on its own, and the
	// delayed Redis import every new pod queues at boot.
	"uretim:redis-aktar":     {Drop: true}, // legacy-names:ignore
	"uretim:temizle":         {Drop: true}, // legacy-names:ignore
	"soz:bayat-tara":         {Drop: true}, // legacy-names:ignore
	"ice-aktar:bayat-tara":   {Drop: true}, // legacy-names:ignore
	"sosyal:bayat-tara":      {Drop: true}, // legacy-names:ignore
	"sosyal:moderasyon-tara": {Drop: true}, // legacy-names:ignore
	"kredi:dolum":            {Drop: true}, // legacy-names:ignore
	"kredi:sure":             {Drop: true}, // legacy-names:ignore
}
