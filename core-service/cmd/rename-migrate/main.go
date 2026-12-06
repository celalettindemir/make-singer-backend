// Command rename-migrate is the one-time operations tool of the native 16
// rename (Turkish to English names). It runs inside the production deploy
// window:
//
//	rename-migrate requeue               move waiting legacy asynq tasks to the English types and queues
//	rename-migrate check-queues          refuse (exit 2) while a legacy asynq queue holds tasks
//	rename-migrate redis [--reverse]     move the durable Redis keys to the new prefixes (or back)
//	rename-migrate r2                    copy live Discover publication objects sosyal/ -> social/ and update the rows (deletes nothing)
//	rename-migrate exports --from-bucket <old public bucket>   copy exports/ objects to the private bucket (deletes nothing)
//	rename-migrate r2 --delete-old       afterwards, delete everything under sosyal/ once every live row is verified on social/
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
	"strings"
	"syscall"
	"time"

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
	exitUsage          = 2 // a required flag is missing or empty
)

const usage = "usage: rename-migrate <requeue|check-queues|redis|r2|exports> [--dry-run] [--reverse (redis only)] [--delete-old (r2 only)] [--from-bucket <name> (exports only, required)]"

// Storage is the minimal object store the r2 subcommand needs.
type Storage interface {
	// Size returns the object size; ok is false when the object does not exist.
	Size(ctx context.Context, key string) (size int64, ok bool, err error)
	Copy(ctx context.Context, src, dst string) error
	Delete(ctx context.Context, key string) error
	// List returns every key under prefix.
	List(ctx context.Context, prefix string) ([]string, error)
}

var _ Storage = (*client.R2Client)(nil)

// deps are the connections a run may use; main fills only what the chosen
// subcommand needs.
type deps struct {
	rdb       *redis.Client
	inspector *asynq.Inspector
	enqueuer  Enqueuer
	pool      *pgxpool.Pool
	storage   Storage
	// buckets and privateBucket serve the exports subcommand.
	buckets       BucketStore
	privateBucket string
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(exitFailure)
	}
	cmd := os.Args[1]
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		fmt.Println(usage)
		os.Exit(exitOK)
	}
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
	case "requeue":
		d.inspector = asynq.NewInspector(redisOpt)
		defer d.inspector.Close()
		c := asynq.NewClient(redisOpt)
		defer c.Close()
		d.enqueuer = c
	case "redis":
		d.rdb = redis.NewClient(&redis.Options{Addr: cfg.Redis.Addr, Password: cfg.Redis.Password, DB: cfg.Redis.DB})
		defer d.rdb.Close()
	case "exports":
		bs, err := newBucketStore(&cfg.R2)
		if err != nil {
			log.Fatalf("R2 client: %v", err)
		}
		d.buckets = bs
		d.privateBucket = cfg.R2.PrivateBucket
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
	deleteOld := fs.Bool("delete-old", false, "r2 only: delete every object under sosyal/ once every live row is verified on social/ (run after the window is confirmed)")
	fromBucket := fs.String("from-bucket", "", "exports only: the old public bucket to copy exports/ from (required)")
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

	if args[0] == "exports" {
		if strings.TrimSpace(*fromBucket) == "" {
			fmt.Fprintln(out, "--from-bucket is required for the exports subcommand")
			return exitUsage
		}
		if strings.TrimSpace(d.privateBucket) == "" {
			fmt.Fprintln(out, "the private bucket (R2_PRIVATE_BUCKET) is empty; refusing to copy")
			return exitUsage
		}
		if strings.TrimSpace(*fromBucket) == d.privateBucket {
			fmt.Fprintln(out, "--from-bucket equals the private bucket; refusing to copy a bucket onto itself")
			return exitUsage
		}
	} else if *fromBucket != "" {
		fmt.Fprintln(out, "--from-bucket applies to the exports subcommand only")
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
	case "requeue":
		var failed int
		failed, err = requeue(d.inspector, d.enqueuer, *dryRun, time.Now(), out)
		if err == nil && failed > 0 {
			err = fmt.Errorf("%d task(s) could not be moved; fix and re-run", failed)
		}
	case "redis":
		err = migrateRedis(ctx, d.rdb, *reverse, *dryRun, out)
	case "exports":
		err = migrateExports(ctx, d.buckets, strings.TrimSpace(*fromBucket), d.privateBucket, *dryRun, out)
	case "r2":
		if *deleteOld {
			err = deleteOldR2(ctx, d.pool, d.storage, *dryRun, out)
		} else {
			err = migrateR2(ctx, d.pool, d.storage, *dryRun, out)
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
