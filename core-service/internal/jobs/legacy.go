package jobs

// LegacyQueues are the asynq queues of the Turkish-named release. The
// one-time migration command (native 16) drains and removes them.
var LegacyQueues = []string{"sosyal", "bakim", "kredi", "soz", "ice-aktar", "bildirim"}

// LegacyRedisPrefixes maps the durable Redis key prefixes of the Turkish-named
// release to their English replacements. Short-lived keys are not migrated.
var LegacyRedisPrefixes = map[string]string{
	"kimlik:at:":      "auth:at:",
	"kimlik:silindi:": "auth:deleted:",
	"kimlik:oturum:":  "auth:session:",
}
