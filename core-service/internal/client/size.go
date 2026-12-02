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
