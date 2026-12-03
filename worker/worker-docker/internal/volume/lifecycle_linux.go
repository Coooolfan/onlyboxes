package volume

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"golang.org/x/sys/unix"
)

type volumeStore struct {
	id     string
	bucket string
	prefix string
	client *s3.Client
}

func openVolumeStore(config string) (volumeStore, error) {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(config, name))
		return strings.TrimSpace(string(b)), err
	}
	endpoint, err := read("endpoint")
	if err != nil {
		return volumeStore{}, err
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasSuffix(endpoint, "/") {
		return volumeStore{}, errors.New("invalid volume endpoint")
	}
	bucket, err := read("bucket")
	if err != nil {
		return volumeStore{}, err
	}
	if bucket == "" || strings.ContainsAny(bucket, "/\\") {
		return volumeStore{}, errors.New("invalid volume bucket")
	}
	region, err := read("region")
	if err != nil && !os.IsNotExist(err) {
		return volumeStore{}, err
	}
	virtualHost := region != ""
	if region == "" {
		region = "us-east-1"
	}
	access, err := read("access")
	if err != nil {
		return volumeStore{}, err
	}
	accessID, secret, ok := strings.Cut(access, ":")
	if !ok || accessID == "" || secret == "" || strings.ContainsAny(access, "\r\n") {
		return volumeStore{}, errors.New("invalid volume credentials")
	}
	prefix, err := readVolumePrefix(config)
	if err != nil {
		return volumeStore{}, err
	}
	backend := endpoint + "\x00" + bucket + "\x00" + strconv.FormatBool(virtualHost)
	// Existing volume records already identify the backend at the default prefix.
	if prefix != defaultVolumePrefix {
		backend += "\x00" + prefix
	}
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(backend)))
	client := s3.New(s3.Options{
		Region:       region,
		BaseEndpoint: aws.String(endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(accessID, secret, ""),
		UsePathStyle: !virtualHost,
	})
	return volumeStore{id: id, bucket: bucket, prefix: prefix, client: client}, nil
}

func VerifyBackend(config, want string) error {
	if want == "" {
		return nil
	}
	store, err := openVolumeStore(config)
	if err != nil {
		return err
	}
	if store.id != want {
		return errors.New("volume storage configuration differs from the registered backend")
	}
	return nil
}

func Manage(ctx context.Context, config string, req LifecycleRequest) (LifecycleResult, error) {
	var result LifecycleResult
	if !Supported() || !filepath.IsAbs(config) || !keyPattern.MatchString(req.Key) {
		return result, errors.New("invalid volume configuration or key")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	store, err := openVolumeStore(config)
	if err != nil {
		return result, err
	}
	if req.Backend != "" && store.id != req.Backend {
		return result, errors.New("volume storage configuration differs from the registered backend")
	}
	if req.NotBeforeUnixMS > time.Now().UnixMilli() {
		return result, ErrInUse
	}
	if req.Operation == "check" {
		return result, store.checkIdle(ctx, req.Key)
	}

	// A previous invocation can still be finishing on this host after a lost
	// connection. Hold the local lock through synchronization or object cleanup.
	if err := os.MkdirAll(filepath.Join(root, "operations"), 0700); err != nil {
		return result, err
	}
	lock, err := os.OpenFile(filepath.Join(root, "operations", req.Key[:2]), os.O_CREATE|os.O_RDWR, 0600)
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
	if req.Operation == "create" {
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
	case "create":
		page, err := store.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(store.bucket), Prefix: aws.String(volumeObjectPrefix(store.prefix, req.Key)), MaxKeys: aws.Int32(1),
		})
		if err != nil {
			return result, err
		}
		mode := "provision"
		if len(page.Contents) > 0 {
			mode = "adopt"
		}
		size, err := provision(ctx, req.Key, config, mode)
		return LifecycleResult{SizeBytes: size, Backend: store.id}, err
	case "delete":
		return result, store.delete(ctx, req.Key)
	default:
		return result, errors.New("invalid volume operation")
	}
}

func provision(ctx context.Context, key, config, mode string) (size int64, err error) {
	l, err := start(ctx, key, config, "", "", mode)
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
	b, err := os.ReadFile(filepath.Join(l.dir(), "size"))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(b), 10, 64)
}

func (s volumeStore) checkIdle(ctx context.Context, key string) error {
	_, err := os.Stat((Lease{Key: key}).dir())
	switch {
	case err == nil:
		return ErrInUse
	case !os.IsNotExist(err):
		return err
	}
	token := volumeObjectPrefix(s.prefix, key) + "s3backer-mounted"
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
	prefix := volumeObjectPrefix(s.prefix, key)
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
