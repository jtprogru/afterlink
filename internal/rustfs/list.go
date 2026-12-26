package rustfs

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// List visits the entire bucket in strict key order. Only a nil return means
// the inventory is complete; earlier pages may have been visited on failure.
func (c *Client) List(ctx context.Context, visit func(key string, size int64) error) error {
	if visit == nil {
		return errInvalid
	}
	const pageSize = 500
	in := &s3.ListObjectsV2Input{Bucket: &c.bucket, MaxKeys: aws.Int32(pageSize)}
	seen := make(map[string]bool)
	var last string
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		out, err := c.api.ListObjectsV2(ctx, in)
		if err != nil {
			return failure(ctx, err)
		}
		if aws.ToString(out.Name) != c.bucket || len(out.CommonPrefixes) != 0 || out.EncodingType != "" ||
			aws.ToString(out.Prefix) != "" || aws.ToString(out.Delimiter) != "" || aws.ToString(out.StartAfter) != "" {
			return ErrUnavailable
		}
		n := len(out.Contents)
		if out.KeyCount == nil || int(*out.KeyCount) != n || n > pageSize || (out.MaxKeys != nil && *out.MaxKeys != pageSize) {
			return ErrUnavailable
		}
		if out.IsTruncated == nil || (n == 0 && (*out.IsTruncated || in.ContinuationToken != nil)) ||
			(out.ContinuationToken != nil && *out.ContinuationToken != aws.ToString(in.ContinuationToken)) {
			return ErrUnavailable
		}
		if *out.IsTruncated {
			next := aws.ToString(out.NextContinuationToken)
			if next == "" || seen[next] {
				return ErrUnavailable
			}
			seen[next] = true
		} else if out.NextContinuationToken != nil {
			return ErrUnavailable
		}

		// Validate the full page before exposing any of it to the caller.
		for _, obj := range out.Contents {
			key := aws.ToString(obj.Key)
			if key <= last || len(key) > 1024 || obj.Size == nil || *obj.Size < 0 {
				return ErrUnavailable
			}
			last = key
		}
		for _, obj := range out.Contents {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := visit(*obj.Key, *obj.Size); err != nil {
				return err
			}
		}
		if !*out.IsTruncated {
			return ctx.Err()
		}
		in.ContinuationToken = out.NextContinuationToken
	}
}
