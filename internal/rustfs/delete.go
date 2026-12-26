package rustfs

import (
	"context"
	"errors"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// DeleteArticleObject deletes one article object and verifies absence with GET.
func (c *Client) DeleteArticleObject(ctx context.Context, id source.ArticleID, key string) error {
	if _, err := store.ParseArtifactKey(id, key); err != nil {
		return errInvalid
	}
	out, err := c.api.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &c.bucket, Key: &key})
	if err != nil {
		if !noSuchKey(err) {
			return failure(ctx, err)
		}
	} else {
		// The SDK accepts other 2xx responses as well.
		resp, ok := middleware.GetRawResponse(out.ResultMetadata).(*smithyhttp.Response)
		if !ok || resp.StatusCode != http.StatusNoContent {
			return ErrUnavailable
		}
	}

	current, err := c.api.GetObject(ctx, &s3.GetObjectInput{Bucket: &c.bucket, Key: &key})
	if err == nil {
		_ = current.Body.Close()
		return ErrUnavailable
	}
	if !noSuchKey(err) {
		return failure(ctx, err)
	}
	return ctx.Err()
}

func noSuchKey(err error) bool {
	resp, ok := errors.AsType[responseError](err)
	if !ok || resp.HTTPStatusCode() != http.StatusNotFound {
		return false
	}
	api, ok := errors.AsType[smithy.APIError](err)
	return ok && api.ErrorCode() == "NoSuchKey"
}
