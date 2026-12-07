package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/makeasinger/api/internal/config"
)

// exportsPrefix is the only prefix the exports subcommand ever touches.
const exportsPrefix = "exports/"

// BucketStore is the object store the exports subcommand needs: unlike
// Storage it addresses two buckets, because the old public bucket is no
// longer part of the server config.
type BucketStore interface {
	// List returns every object (key and size) under prefix in the bucket.
	List(ctx context.Context, bucket, prefix string) (map[string]int64, error)
	// Size returns the object size; ok is false when the object does not exist.
	Size(ctx context.Context, bucket, key string) (size int64, ok bool, err error)
	// Copy copies srcBucket/key to dstBucket/key server-side.
	Copy(ctx context.Context, srcBucket, dstBucket, key string) error
}

// migrateExports copies every object under exports/ from the source bucket to
// the destination bucket under the same key, verifying the size of each copy.
// Objects already in the destination with the source size are left alone; a
// destination object with a different size is a failure (it is never
// overwritten). It NEVER deletes anything.
func migrateExports(ctx context.Context, st BucketStore, fromBucket, toBucket string, dryRun bool, out io.Writer) error {
	src, err := st.List(ctx, fromBucket, exportsPrefix)
	if err != nil {
		return fmt.Errorf("list %s%s: %w", fromBucket+"/", exportsPrefix, err)
	}
	keys := make([]string, 0, len(src))
	for k := range src {
		if strings.HasPrefix(k, exportsPrefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	var copied, present, failed int
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := src[k]
		dsz, ok, err := st.Size(ctx, toBucket, k)
		if err != nil {
			fmt.Fprintf(out, "%s: %v\n", k, err)
			failed++
			continue
		}
		if ok {
			if dsz == want {
				present++
			} else {
				fmt.Fprintf(out, "%s: destination size %d differs from source size %d, not overwritten\n", k, dsz, want)
				failed++
			}
			continue
		}
		if dryRun {
			copied++
			continue
		}
		if err := st.Copy(ctx, fromBucket, toBucket, k); err != nil {
			fmt.Fprintf(out, "%s: copy: %v\n", k, err)
			failed++
			continue
		}
		dsz, ok, err = st.Size(ctx, toBucket, k)
		switch {
		case err != nil:
			fmt.Fprintf(out, "%s: verify: %v\n", k, err)
			failed++
		case !ok || dsz != want:
			fmt.Fprintf(out, "%s: copy did not verify (size %d, want %d)\n", k, dsz, want)
			failed++
		default:
			copied++
		}
	}
	verb := "copied"
	if dryRun {
		verb = "would copy"
	}
	fmt.Fprintf(out, "exports: %s %d, already present %d, failed %d\n", verb, copied, present, failed)
	if failed > 0 {
		return fmt.Errorf("%d export object(s) failed; fix and re-run", failed)
	}
	return nil
}

// s3BucketStore is the BucketStore over Cloudflare R2.
type s3BucketStore struct {
	s3 *s3.Client
}

var _ BucketStore = (*s3BucketStore)(nil)

// newBucketStore builds an S3 client for the account in cfg.
func newBucketStore(cfg *config.R2Config) (*s3BucketStore, error) {
	if cfg.AccountID == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, errors.New("R2 configuration incomplete")
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")),
		awsconfig.WithRegion("auto"),
	)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	endpoint := fmt.Sprintf("https://%s.r2.cloudflarestorage.com", cfg.AccountID)
	return &s3BucketStore{s3: s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
	})}, nil
}

func (s *s3BucketStore) List(ctx context.Context, bucket, prefix string) (map[string]int64, error) {
	p := s3.NewListObjectsV2Paginator(s.s3, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
	objs := map[string]int64{}
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			objs[aws.ToString(o.Key)] = aws.ToInt64(o.Size)
		}
	}
	return objs, nil
}

func (s *s3BucketStore) Size(ctx context.Context, bucket, key string) (int64, bool, error) {
	out, err := s.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		var nf *s3types.NotFound
		var ae smithy.APIError
		if errors.As(err, &nf) || (errors.As(err, &ae) && (ae.ErrorCode() == "NotFound" || ae.ErrorCode() == "NoSuchKey")) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return aws.ToInt64(out.ContentLength), true, nil
}

func (s *s3BucketStore) Copy(ctx context.Context, srcBucket, dstBucket, key string) error {
	_, err := s.s3.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(dstBucket),
		Key:        aws.String(key),
		CopySource: aws.String(copySource(srcBucket, key)),
	})
	return err
}

// copySource is the x-amz-copy-source value: bucket/key with every key
// segment percent-encoded (a space or "+" in a key would otherwise name a
// different object), the "/" separators kept.
func copySource(bucket, key string) string {
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return bucket + "/" + strings.Join(segs, "/")
}
