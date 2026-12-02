package credit

// Asynq names of the credit queue.
const (
	// TaskTypeNotification replays a store webhook that failed to process.
	TaskTypeNotification = "credit:notification"
	// TaskTypeRefill runs the yearly refill, the resync and the pruning.
	TaskTypeRefill = "credit:refill"
	// TaskTypeExpire sweeps expired lots, ends campaigns by date and retries
	// missing signup gifts.
	TaskTypeExpire = "credit:expiry"
	// QueueCredit is the asynq queue of the credit tasks.
	QueueCredit = "credit"
)
