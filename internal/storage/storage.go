// Package storage wraps an S3-compatible object store (the user's S4 server,
// MinIO in dev) for template sources and export archives.
package storage

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"sandbox-engine/internal/config"
)

var ErrNotConfigured = errors.New(
	"s4 storage not configured (set S4_ENDPOINT, S4_BUCKET, S4_ACCESS_KEY, S4_SECRET_KEY)")

// Storage is nil when S4 is not configured; every method guards the nil
// receiver and returns ErrNotConfigured so the engine boots without storage.
type Storage struct {
	cli    *minio.Client
	bucket string
	region string
}

func New(cfg *config.Config) (*Storage, error) {
	if cfg.S4Endpoint == "" {
		return nil, nil
	}
	// Accept endpoint with or without scheme; strip a scheme if present.
	host := cfg.S4Endpoint
	secure := cfg.S4UseSSL
	if u, err := url.Parse(cfg.S4Endpoint); err == nil && u.Scheme != "" {
		secure = u.Scheme == "https"
		host = u.Host
	}
	cli, err := minio.New(host, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.S4AccessKey, cfg.S4SecretKey, ""),
		Secure: secure,
		Region: cfg.S4Region,
	})
	if err != nil {
		return nil, err
	}
	return &Storage{cli: cli, bucket: cfg.S4Bucket, region: cfg.S4Region}, nil
}

// EnsureBucket creates the bucket when missing (dev convenience; on real S4
// the operator usually pre-creates it).
func (s *Storage) EnsureBucket(ctx context.Context) error {
	if s == nil {
		return ErrNotConfigured
	}
	ok, err := s.cli.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return s.cli.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{Region: s.region})
}

func (s *Storage) PutObject(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	if s == nil {
		return ErrNotConfigured
	}
	_, err := s.cli.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{
		ContentType: contentType,
	})
	return err
}

func (s *Storage) GetObject(ctx context.Context, key string) (io.ReadCloser, error) {
	if s == nil {
		return nil, ErrNotConfigured
	}
	return s.cli.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
}

func (s *Storage) GetToFile(ctx context.Context, key, dst string) error {
	r, err := s.GetObject(ctx, key)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(f, r)
	if err := f.Close(); err != nil && cpErr == nil {
		cpErr = err
	}
	return cpErr
}

func (s *Storage) PresignedGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if s == nil {
		return "", ErrNotConfigured
	}
	u, err := s.cli.PresignedGetObject(ctx, s.bucket, key, ttl, url.Values{})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *Storage) DeleteObject(ctx context.Context, key string) error {
	if s == nil {
		return ErrNotConfigured
	}
	return s.cli.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}
