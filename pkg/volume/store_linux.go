//go:build linux && (amd64 || arm64)

package volume

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"golang.org/x/sys/unix"
)

type volumeStore struct {
	id     string
	bucket string
	prefix string
	client *s3.Client
}

func openVolumeStore(configDir string) (volumeStore, error) {
	cfg, err := readConfig(configDir)
	if err != nil {
		return volumeStore{}, err
	}
	virtualHost := cfg.GetRegion() != ""
	region := cfg.GetRegion()
	if region == "" {
		region = "us-east-1"
	}
	client := s3.New(s3.Options{
		Region:       region,
		BaseEndpoint: aws.String(cfg.GetEndpoint()),
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.GetAccessKeyId(), cfg.GetSecretAccessKey(), ""),
		UsePathStyle: !virtualHost,
	})
	return volumeStore{
		id:     volumeproto.BackendID(cfg),
		bucket: cfg.GetBucket(),
		prefix: cfg.GetPrefix(),
		client: client,
	}, nil
}

func VerifyBackend(configDir, want string) error {
	if want == "" {
		return nil
	}
	cfg, err := readConfig(configDir)
	if err != nil {
		return err
	}
	if volumeproto.BackendID(cfg) != want {
		return errors.New("volume storage configuration differs from the registered backend")
	}
	return nil
}

func Manage(ctx context.Context, configDir string, req volumeproto.LifecycleRequest) (volumeproto.LifecycleResult, error) {
	var result volumeproto.LifecycleResult
	if !filepath.IsAbs(configDir) || !volumeproto.IsValidKey(req.Key) {
		return result, errors.New("invalid volume configuration or key")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	store, err := openVolumeStore(configDir)
	if err != nil {
		return result, err
	}
	if req.Backend != "" && store.id != req.Backend {
		return result, errors.New("volume storage configuration differs from the registered backend")
	}
	if req.NotBeforeUnixMS > time.Now().UnixMilli() {
		return result, ErrInUse
	}
	if req.Operation == volumeproto.OpCheck {
		return result, store.checkIdle(ctx, req.Key)
	}

	// A previous invocation can still be finishing on this host after a lost
	// connection. Hold the local lock through synchronization or object cleanup.
	if err := os.MkdirAll(filepath.Join(Root, "operations"), 0700); err != nil {
		return result, err
	}
	lock, err := os.OpenFile(filepath.Join(Root, "operations", req.Key[:2]), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return result, ErrInUse
		}
		return result, err
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}
	if req.Operation == volumeproto.OpCreate {
		l, err := readLease(req.Key)
		if err == nil && l.Worker == "" && l.Session == "" {
			if err := Release(ctx, l.ID); err != nil {
				return result, err
			}
		}
	}
	if err := store.checkIdle(ctx, req.Key); err != nil {
		return result, err
	}
	switch req.Operation {
	case volumeproto.OpCreate:
		page, err := store.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(store.bucket), Prefix: aws.String(volumeproto.ObjectPrefix(store.prefix, req.Key)), MaxKeys: aws.Int32(1),
		})
		if err != nil {
			return result, err
		}
		mode := "provision"
		if len(page.Contents) > 0 {
			mode = "adopt"
		}
		size, err := provision(ctx, req.Key, configDir, mode)
		return volumeproto.LifecycleResult{SizeBytes: size, Backend: store.id}, err
	case volumeproto.OpDelete:
		return result, store.delete(ctx, req.Key)
	default:
		return result, errors.New("invalid volume operation")
	}
}

func provision(ctx context.Context, key, configDir, mode string) (size int64, err error) {
	l, reply, err := start(ctx, key, configDir, "", "", mode)
	if l.ID != "" {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			err = errors.Join(err, Release(cleanup, l.ID))
		}()
	}
	if err != nil {
		return 0, err
	}
	if reply.SizeBytes <= 0 {
		return 0, errors.New("missing provisioned volume size")
	}
	return reply.SizeBytes, nil
}

func (s volumeStore) checkIdle(ctx context.Context, key string) error {
	_, err := os.Stat((Lease{Key: key}).dir())
	switch {
	case err == nil:
		return ErrInUse
	case !os.IsNotExist(err):
		return err
	}
	token := volumeproto.ObjectPrefix(s.prefix, key) + "s3backer-mounted"
	page, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket), Prefix: aws.String(token), MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return err
	}
	for _, obj := range page.Contents {
		if aws.ToString(obj.Key) == token {
			return ErrInUse
		}
	}
	return nil
}

func (s volumeStore) delete(ctx context.Context, key string) error {
	prefix := volumeproto.ObjectPrefix(s.prefix, key)
	// Re-list the first page after each batch. Some providers tie continuation
	// tokens to the objects being removed.
	for {
		page, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(s.bucket), Prefix: aws.String(prefix),
		})
		if err != nil {
			return err
		}
		objects := make([]types.ObjectIdentifier, 0, len(page.Contents))
		for _, obj := range page.Contents {
			name := aws.ToString(obj.Key)
			if !strings.HasPrefix(name, prefix) {
				return errors.New("storage returned an object outside the volume prefix")
			}
			if name == prefix+"s3backer-mounted" {
				return ErrInUse
			}
			objects = append(objects, types.ObjectIdentifier{Key: obj.Key})
		}
		if len(objects) == 0 {
			return nil
		}
		result, err := s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(s.bucket), Delete: &types.Delete{Objects: objects, Quiet: aws.Bool(true)},
		}, addDeleteContentMD5)
		if err != nil {
			return err
		}
		if len(result.Errors) > 0 {
			return fmt.Errorf("storage rejected deletion of %d volume objects", len(result.Errors))
		}
	}
}

// Some S3-compatible servers require a Content-MD5 header for DeleteObjects.
func addDeleteContentMD5(options *s3.Options) {
	options.APIOptions = append(options.APIOptions, func(stack *middleware.Stack) error {
		return stack.Build.Add(middleware.BuildMiddlewareFunc("VolumeDeleteContentMD5",
			func(ctx context.Context, input middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
				req, ok := input.Request.(*smithyhttp.Request)
				if !ok || req.GetStream() == nil {
					return middleware.BuildOutput{}, middleware.Metadata{}, errors.New("volume deletion request body is missing")
				}
				hash := md5.New()
				if _, err := io.Copy(hash, req.GetStream()); err != nil {
					return middleware.BuildOutput{}, middleware.Metadata{}, err
				}
				if err := req.RewindStream(); err != nil {
					return middleware.BuildOutput{}, middleware.Metadata{}, err
				}
				req.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(hash.Sum(nil)))
				return next.HandleBuild(ctx, input)
			}), middleware.After)
	})
}
