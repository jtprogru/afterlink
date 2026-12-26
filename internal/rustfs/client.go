// Package rustfs handles immutable objects in a private local S3 bucket.
package rustfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/logging"
)

var (
	ErrExists      = errors.New("условная запись отклонена, требуется сверка объекта")
	ErrNotFound    = fmt.Errorf("объект не найден: %w", fs.ErrNotExist)
	ErrDenied      = errors.New("доступ к хранилищу запрещён")
	ErrUnavailable = errors.New("не удалось выполнить операцию с хранилищем")
	errInvalid     = errors.New("неверные параметры хранилища")
	bucketName     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	objectKey      = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*$`)
)

// Client allows deletion only by canonical article key and never overwrites objects.
type Client struct {
	api    *s3.Client
	bucket string
}

// New accepts only an explicit loopback endpoint and static client credentials.
func New(endpoint, bucket, id, secret string) (*Client, error) {
	host, ok := strings.CutPrefix(endpoint, "http://")
	addr, err := netip.ParseAddrPort(host)
	if !ok || err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || !bucketName.MatchString(bucket) || id == "" || secret == "" {
		return nil, errInvalid
	}
	api := s3.New(s3.Options{
		BaseEndpoint: aws.String(endpoint), Region: "us-east-1", UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: id, SecretAccessKey: secret}, nil
		}),
		HTTPClient: &http.Client{
			Transport:     &http.Transport{DisableCompression: true, IdleConnTimeout: time.Minute},
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Logger: logging.Nop{}, Retryer: aws.NopRetryer{},
	})
	return &Client{api: api, bucket: bucket}, nil
}

// Open returns a stream owned by the caller. Only NoSuchKey means absence.
func (c *Client) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if len(key) > 1024 || !objectKey.MatchString(key) {
		return nil, errInvalid
	}
	out, err := c.api.GetObject(ctx, &s3.GetObjectInput{Bucket: &c.bucket, Key: &key})
	if err != nil {
		if _, ok := errors.AsType[*types.NoSuchKey](err); ok {
			return nil, ErrNotFound
		}
		return nil, failure(ctx, err)
	}
	return out.Body, nil
}

// PutIfAbsent issues one conditional PUT. A lost reply requires reading back the same key.
func (c *Client) PutIfAbsent(ctx context.Context, key string, data []byte) error {
	if len(key) > 1024 || !objectKey.MatchString(key) || len(data) == 0 || len(data) > 32<<20 {
		return errInvalid
	}
	_, err := c.api.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &c.bucket, Key: &key, IfNoneMatch: aws.String("*"), Body: bytes.NewReader(data),
	})
	if err == nil {
		return nil
	}
	if resp, ok := errors.AsType[responseError](err); ok && (resp.HTTPStatusCode() == 412 || resp.HTTPStatusCode() == 409) {
		return ErrExists
	}
	return failure(ctx, err)
}

// Empty checks the whole destination, including keys unrelated to Afterlink.
func (c *Client) Empty(ctx context.Context) (bool, error) {
	out, err := c.api.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &c.bucket, MaxKeys: aws.Int32(1)})
	if err != nil {
		return false, failure(ctx, err)
	}
	if out.KeyCount == nil || out.IsTruncated == nil || out.Name == nil || *out.Name != c.bucket {
		return false, ErrUnavailable
	}
	return *out.KeyCount == 0 && !*out.IsTruncated && len(out.Contents) == 0 && len(out.CommonPrefixes) == 0, nil
}

type responseError interface {
	error
	HTTPStatusCode() int
}

// Never return the SDK diagnostic: it can include a signed request or server text.
func failure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if resp, ok := errors.AsType[responseError](err); ok && (resp.HTTPStatusCode() == 403 || resp.HTTPStatusCode() == 401) {
		return ErrDenied
	}
	return ErrUnavailable
}
