package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

var (
	ErrNotFound          = errors.New("file not found")
	ErrInvalidStorageKey = errors.New("invalid storage key")
)

type StorageOptions struct {
	Type            string `json:"type"`
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyID"`
	SecretAccessKey string `json:"secretAccessKey"`
	CacheDir        string `json:"cacheDir"`
	MetaCacheFile   string `json:"-"`
}

type Storage interface {
	Stat(key string) (stat Stat, err error)
	StatContext(ctx context.Context, key string) (stat Stat, err error)
	Get(key string) (content io.ReadCloser, stat Stat, err error)
	Create(ctx context.Context, key string, data []byte) (created bool, err error)
	Put(key string, r io.Reader) error
	PutContext(ctx context.Context, key string, r io.Reader) error
	Delete(key string) error
	List(prefix string) (keys []string, err error)
	DeleteAll(prefix string) (deletedKeys []string, err error)
}

type Stat interface {
	Size() int64
	ModTime() time.Time
}

func New(options *StorageOptions) (storage Storage, err error) {
	switch options.Type {
	case "fs":
		return NewFSStorage(options.Endpoint)
	case "s3":
		return NewS3Storage(options)
	default:
		return nil, errors.New("unsupported storage type")
	}
}
