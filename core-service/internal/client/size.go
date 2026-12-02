package client

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Size runs HeadObject in the key's bucket and returns the object size in
// bytes. A missing object is (0, false, nil).
func (c *R2Client) Size(ctx context.Context, key string) (int64, bool, error) {
	out, err := c.s3Client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(BucketFor(key, c.cfg)),
		Key:    aws.String(key),
	})
	if err != nil {
		if isNotFound(err) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("failed to read R2 object size: %w", err)
	}
	return aws.ToInt64(out.ContentLength), true, nil
}

// List returns every key under prefix in the prefix's bucket, page by page.
// The prefix must end with "/" and be more than "/" so it can never list a whole
// bucket.
func (c *R2Client) List(ctx context.Context, prefix string) ([]string, error) {
	if len(prefix) < 2 || prefix[len(prefix)-1] != '/' {
		return nil, fmt.Errorf("unsafe prefix rejected: %q", prefix)
	}
	paginator := s3.NewListObjectsV2Paginator(c.s3Client, &s3.ListObjectsV2Input{
		Bucket: aws.String(BucketFor(prefix, c.cfg)),
		Prefix: aws.String(prefix),
	})
	var keys []string
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return keys, fmt.Errorf("R2 listing failed: %w", err)
		}
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	return keys, nil
}
