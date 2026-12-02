// Command rename-migrate is the one-time operations tool of the native 16
// rename (Turkish to English names). It runs inside the production deploy
// window:
//
//	rename-migrate check-queues          refuse (exit 2) while a legacy asynq queue holds tasks
//	rename-migrate redis [--reverse]     move the durable Redis keys to the new prefixes (or back)
//	rename-migrate r2                    copy Discover publication objects sosyal/ -> social/ and update the rows (deletes nothing)
//	rename-migrate r2 --delete-old       afterwards, delete old objects whose verified social/ copy exists
//
// Every subcommand is idempotent and safe to re-run after a partial failure;
// --dry-run changes nothing. It reads the same environment as the server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/identity"
)

// Exit codes. Queues that still hold tasks are a distinct, expected refusal.
const (
	exitOK             = 0
	exitFailure        = 1
	exitQueuesNotEmpty = 2
)

const usage = "usage: rename-migrate <check-queues|redis|r2> [--dry-run] [--reverse (redis only)] [--delete-old (r2 only)]"

// Storage is the minimal object store the r2 subcommand needs.
type Storage interface {
	// Size returns the object size; ok is false when the object does not exist.
	Size(ctx context.Context, key string) (size int64, ok bool, err error)
	Copy(ctx context.Context, src, dst string) error
	Delete(ctx context.Context, key string) error
}

var _ Storage = (*client.R2Client)(nil)

// deps are the connections a run may use; main fills only what the chosen
// subcommand needs.
type deps struct {
	rdb       *redis.Client
	inspector *asynq.Inspector
	pool      *pgxpool.Pool
	storage   Storage
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(exitFailure)
	}
	cmd := os.Args[1]
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d := &deps{}
	redisOpt := asynq.RedisClientOpt{Addr: cfg.Redis.Addr, Password: cfg.Redis.Password, DB: cfg.Redis.DB}
	switch cmd {
	case "check-queues":
		d.inspector = asynq.NewInspector(redisOpt)
		defer d.inspector.Close()
	case "redis":
		d.rdb = redis.NewClient(&redis.Options{Addr: cfg.Redis.Addr, Password: cfg.Redis.Password, DB: cfg.Redis.DB})
		defer d.rdb.Close()
	case "r2":
		if cfg.R2.AccessKeyID == "" || cfg.R2.SecretAccessKey == "" {
			log.Fatalf("R2 is not configured")
		}
		r2, err := client.NewR2Client(&cfg.R2)
		if err != nil {
			log.Fatalf("R2 client: %v", err)
		}
		d.storage = r2
		d.pool, err = identity.Connect(ctx, cfg.Auth.DBURL)
		if err != nil {
			log.Fatalf("database: %v", err)
		}
		defer d.pool.Close()
	}
	code := run(ctx, os.Args[1:], d, os.Stdout)
	stop()
	os.Exit(code)
}

// run executes one subcommand and returns the process exit code.
func run(ctx context.Context, args []string, d *deps, out io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(out, usage)
		return exitFailure
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(out)
	dryRun := fs.Bool("dry-run", false, "report what would change, change nothing")
	reverse := fs.Bool("reverse", false, "redis only: move keys back to the legacy prefixes (rollback)")
	deleteOld := fs.Bool("delete-old", false, "r2 only: delete old sosyal/ objects whose social/ copy is verified (run after the window is confirmed)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(out, usage)
		return exitFailure
	}
	if *reverse && args[0] != "redis" {
		fmt.Fprintln(out, "--reverse applies to the redis subcommand only")
		return exitFailure
	}

	if *deleteOld && args[0] != "r2" {
		fmt.Fprintln(out, "--delete-old applies to the r2 subcommand only")
		return exitFailure
	}

	var err error
	switch args[0] {
	case "check-queues":
		var empty bool
		empty, err = checkQueues(d.inspector, out)
		if err == nil && !empty {
			return exitQueuesNotEmpty
		}
	case "redis":
		err = migrateRedis(ctx, d.rdb, *reverse, *dryRun, out)
	case "r2":
		var res r2Result
		res, err = migrateR2(ctx, d.pool, d.storage, *dryRun, *deleteOld, out)
		if err == nil && (res.failed > 0 || res.legacyLeft > 0) {
			err = fmt.Errorf("%d publication(s) failed and %d remain on sosyal/; fix and re-run", res.failed, res.legacyLeft)
		}
	default:
		fmt.Fprintln(out, usage)
		return exitFailure
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(out, "cancelled")
		}
		fmt.Fprintf(out, "ERROR: %v\n", err)
		return exitFailure
	}
	return exitOK
}
