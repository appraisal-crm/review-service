package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/google/uuid"
)

type ReportStorage interface {
	KeyFor(id uuid.UUID, filename string) string
	PresignUpload(ctx context.Context, key string) (string, error)
	Exists(ctx context.Context, key string) (bool, error)
	PresignDownload(ctx context.Context, key string) (string, error)
}

type CloudStorage struct {
	server *s3.Client
	public *s3.PresignClient
	bucket string
}

func New(ctx context.Context, endpoint, publicEndpoint, region, bucket string) (*CloudStorage, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, err
	}
	client := func(base string) *s3.Client {
		return s3.NewFromConfig(cfg, func(opts *s3.Options) {
			opts.BaseEndpoint = aws.String(base)
			opts.UsePathStyle = true
			opts.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		})
	}
	return &CloudStorage{server: client(endpoint), public: s3.NewPresignClient(client(publicEndpoint)), bucket: bucket}, nil
}

func (s *CloudStorage) KeyFor(id uuid.UUID, filename string) string {
	name := path.Base(strings.ReplaceAll(filename, "\\", "/"))
	return fmt.Sprintf("appraisals/%s/%s-%s", id, uuid.NewString(), name)
}

func (s *CloudStorage) PresignUpload(ctx context.Context, key string) (string, error) {
	req, err := s.public.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), IfNoneMatch: aws.String("*"),
	}, s3.WithPresignExpires(10*time.Minute))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func (s *CloudStorage) Exists(ctx context.Context, key string) (bool, error) {
	result, err := s.server.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		var response *smithyhttp.ResponseError
		if errors.As(err, &response) && response.HTTPStatusCode() == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return aws.ToInt64(result.ContentLength) > 0, nil
}

func (s *CloudStorage) PresignDownload(ctx context.Context, key string) (string, error) {
	req, err := s.public.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), ResponseContentDisposition: aws.String("attachment"),
	}, s3.WithPresignExpires(2*time.Minute))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}
