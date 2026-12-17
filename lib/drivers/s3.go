package drivers

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rhnvrm/simples3"
	"github.com/rs/zerolog"
)

type s3Driver struct{ logger zerolog.Logger }

func NewS3Driver(logger zerolog.Logger) *s3Driver {
	return &s3Driver{logger: logger}
}

// resolveClient builds an S3 client plus the bucket/key resolved from
// remote, shared by Sync and SyncBack.
func (d *s3Driver) resolveClient(remote Remote) (client *simples3.S3, bucket, key string, err error) {
	bucket, key, endpointFromURL, err := parseS3Location(remote.URL)
	if err != nil {
		return nil, "", "", err
	}
	if strings.TrimSpace(remote.Path) != "" {
		key = strings.TrimPrefix(strings.TrimSpace(remote.Path), "/")
	}

	region := firstEnv("XTRA_SYNC_S3_REGION", "AWS_REGION")
	if region == "" {
		region = "us-east-1"
	}

	access := strings.TrimSpace(remote.User)
	secret := strings.TrimSpace(remote.Password)
	if access == "" || secret == "" {
		return nil, "", "", fmt.Errorf("s3 requires credentials in resolved remote.user/remote.password")
	}

	client = simples3.New(region, access, secret)
	endpoint := firstEnv("XTRA_SYNC_S3_ENDPOINT")
	if endpoint == "" {
		endpoint = endpointFromURL
	}
	if endpoint != "" {
		client.SetEndpoint(endpoint)
	}

	return client, bucket, key, nil
}

func (d *s3Driver) Sync(remote Remote) error {
	client, bucket, key, err := d.resolveClient(remote)
	if err != nil {
		return err
	}

	objects, prefix, err := d.resolveObjects(client, bucket, key)
	if err != nil {
		return err
	}

	signature := objectsSignature(objects)
	cacheRoot := filepath.Join(os.TempDir(), "xtralink-cache", "s3", hashString(remote.URL+"|"+key))
	cacheState := filepath.Join(cacheRoot, ".state")

	cacheDataDir := filepath.Join(cacheRoot, "data")
	cacheFresh := cacheHasSignature(cacheState, signature)
	if _, err := os.Stat(cacheDataDir); os.IsNotExist(err) {
		cacheFresh = false
	}

	if !cacheFresh {
		if err := os.RemoveAll(cacheDataDir); err != nil {
			return fmt.Errorf("could not clear s3 cache dir (%s): %w", cacheDataDir, err)
		}
		if err := os.MkdirAll(cacheDataDir, 0o755); err != nil {
			return fmt.Errorf("could not create s3 cache dir (%s): %w", cacheDataDir, err)
		}

		for _, obj := range objects {
			if strings.HasSuffix(obj.Key, "/") {
				continue
			}

			rel := strings.TrimPrefix(obj.Key, prefix)
			if prefix != "" && rel == obj.Key {
				return fmt.Errorf("s3 object key is outside resolved prefix: key=%q prefix=%q", obj.Key, prefix)
			}
			if strings.TrimSpace(rel) == "" {
				continue
			}

			rel = filepath.FromSlash(rel)
			if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("resolved relative key escapes destination: key=%q rel=%q", obj.Key, rel)
			}
			dst := filepath.Join(cacheDataDir, rel)
			if err := d.downloadSingleObject(client, bucket, obj.Key, dst); err != nil {
				return fmt.Errorf("s3 download failed for %s: %w", obj.Key, err)
			}
		}

		if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
			return fmt.Errorf("could not create s3 cache root (%s): %w", cacheRoot, err)
		}
		if err := os.WriteFile(cacheState, []byte(signature), 0o644); err != nil {
			return fmt.Errorf("could not write s3 cache state (%s): %w", cacheState, err)
		}
		d.logger.Info().
			Str("bucket", bucket).
			Str("prefix", prefix).
			Str("cache_root", cacheRoot).
			Msg("refreshed s3 cache")
	} else {
		d.logger.Debug().
			Str("bucket", bucket).
			Str("prefix", prefix).
			Msg("s3 cache unchanged")
	}

	if err := syncPathMirror(cacheDataDir, remote.ResolvedLocalPath); err != nil {
		return fmt.Errorf("could not mirror s3 cache to target (%s -> %s): %w", cacheDataDir, remote.ResolvedLocalPath, err)
	}

	d.logger.Info().
		Str("bucket", bucket).
		Str("prefix", prefix).
		Str("target", remote.ResolvedLocalPath).
		Int("object_count", len(objects)).
		Msg("synced s3 objects")
	return nil
}

// Revision is a hash of the object listing Sync compares its cache with.
func (d *s3Driver) Revision(remote Remote) (string, error) {
	client, bucket, key, err := d.resolveClient(remote)
	if err != nil {
		return "", err
	}
	objects, _, err := d.resolveObjects(client, bucket, key)
	if err != nil {
		return "", err
	}
	return hashString(objectsSignature(objects)), nil
}

// SyncBack carries the changes of a local mirror with a manifest back to
// its bucket/prefix (s. syncBackChanges). Without a manifest it mirrors
// remote.ResolvedLocalPath back: every local file is (re-)uploaded, and any
// object under the prefix with no matching local file is deleted - a full
// reconciliation rather than an incremental diff.
func (d *s3Driver) SyncBack(remote Remote) error {
	if remote.ManifestPath != "" {
		return d.syncBackChanges(remote)
	}
	client, bucket, key, err := d.resolveClient(remote)
	if err != nil {
		return err
	}

	prefix := key
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	localFiles := map[string]bool{}
	uploaded := 0

	err = filepath.WalkDir(remote.ResolvedLocalPath, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(remote.ResolvedLocalPath, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		localFiles[rel] = true

		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()

		if _, err := client.FileUpload(simples3.UploadInput{
			Bucket:    bucket,
			ObjectKey: prefix + rel,
			FileName:  entry.Name(),
			Body:      f,
		}); err != nil {
			return fmt.Errorf("s3 upload failed for %s: %w", prefix+rel, err)
		}
		uploaded++
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("local directory does not exist: %s", remote.ResolvedLocalPath)
		}
		return fmt.Errorf("could not sync fs directory back to s3://%s/%s: %w", bucket, prefix, err)
	}

	listing, err := client.List(simples3.ListInput{Bucket: bucket, Prefix: prefix})
	if err != nil {
		return fmt.Errorf("s3 list failed while syncing back to s3://%s/%s: %w", bucket, prefix, err)
	}

	deleted := 0
	for _, obj := range listing.Objects {
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		rel := strings.TrimPrefix(obj.Key, prefix)
		if localFiles[rel] {
			continue
		}
		if err := client.FileDelete(simples3.DeleteInput{Bucket: bucket, ObjectKey: obj.Key}); err != nil {
			return fmt.Errorf("s3 delete failed for %s: %w", obj.Key, err)
		}
		deleted++
	}

	d.logger.Info().
		Str("bucket", bucket).
		Str("prefix", prefix).
		Str("source", remote.ResolvedLocalPath).
		Int("uploaded", uploaded).
		Int("deleted", deleted).
		Msg("synced s3 objects back")
	return nil
}

// syncBackChanges uploads the files changed in the local mirror since its
// manifest was recorded and deletes the objects of the files removed
// locally. Unlike the full reconciliation above, it leaves alone what
// reached the bucket in the meantime and does not upload unchanged files,
// so it also suits packages with bulk data.
func (d *s3Driver) syncBackChanges(remote Remote) error {
	client, bucket, key, err := d.resolveClient(remote)
	if err != nil {
		return err
	}
	prefix := key
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	c, err := changesSinceManifest(remote)
	if err != nil {
		return fmt.Errorf("could not sync fs directory back to s3://%s/%s: %w", bucket, prefix, err)
	}
	for _, rel := range c.upload {
		if err := d.uploadFile(client, bucket, prefix+rel, filepath.Join(remote.ResolvedLocalPath, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("s3 upload failed for %s: %w", prefix+rel, err)
		}
	}
	for _, rel := range c.remove {
		if err := client.FileDelete(simples3.DeleteInput{Bucket: bucket, ObjectKey: prefix + rel}); err != nil {
			return fmt.Errorf("s3 delete failed for %s: %w", prefix+rel, err)
		}
	}
	if err := WriteManifest(remote.ManifestPath, c.local); err != nil {
		return err
	}

	d.logger.Info().
		Str("bucket", bucket).
		Str("prefix", prefix).
		Str("source", remote.ResolvedLocalPath).
		Int("uploaded", len(c.upload)).
		Int("deleted", len(c.remove)).
		Msg("synced s3 changes back")
	return nil
}

func (d *s3Driver) uploadFile(client *simples3.S3, bucket, objectKey, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = client.FileUpload(simples3.UploadInput{
		Bucket:    bucket,
		ObjectKey: objectKey,
		FileName:  filepath.Base(path),
		Body:      f,
	})
	return err
}

func (d *s3Driver) resolveObjects(client *simples3.S3, bucket, key string) ([]simples3.Object, string, error) {
	if key == "" {
		list, err := client.List(simples3.ListInput{Bucket: bucket, Prefix: ""})
		if err != nil {
			return nil, "", fmt.Errorf("s3 list failed for s3://%s/: %w", bucket, err)
		}
		if len(list.Objects) == 0 {
			return nil, "", fmt.Errorf("no s3 objects found for s3://%s/", bucket)
		}
		return list.Objects, "", nil
	}

	listNoSlash, err := client.List(simples3.ListInput{Bucket: bucket, Prefix: key})
	if err != nil {
		return nil, "", fmt.Errorf("s3 list failed for s3://%s/%s: %w", bucket, key, err)
	}
	for _, obj := range listNoSlash.Objects {
		if obj.Key == key {
			return nil, "", fmt.Errorf("remote.path must point to a directory, but got file: %s", key)
		}
	}

	if !strings.HasSuffix(key, "/") {
		pref := key + "/"
		listSlash, err := client.List(simples3.ListInput{Bucket: bucket, Prefix: pref})
		if err != nil {
			return nil, "", fmt.Errorf("s3 list failed for s3://%s/%s: %w", bucket, pref, err)
		}
		if len(listSlash.Objects) > 0 {
			return listSlash.Objects, pref, nil
		}
	}

	if len(listNoSlash.Objects) > 0 {
		return listNoSlash.Objects, key, nil
	}

	return nil, "", fmt.Errorf("no s3 objects found for s3://%s/%s", bucket, key)
}

func (d *s3Driver) downloadSingleObject(client *simples3.S3, bucket, key, destination string) error {
	rc, err := client.FileDownload(simples3.DownloadInput{
		Bucket:    bucket,
		ObjectKey: key,
	})
	if err != nil {
		return err
	}
	defer rc.Close()

	return writeReaderToFile(rc, destination)
}

func objectsSignature(objects []simples3.Object) string {
	parts := make([]string, 0, len(objects))
	for _, o := range objects {
		parts = append(parts, fmt.Sprintf("%s|%s|%d|%s", o.Key, o.ETag, o.Size, o.LastModified))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

func cacheHasSignature(stateFile, signature string) bool {
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == strings.TrimSpace(signature)
}

func hashString(v string) string {
	s := sha1.Sum([]byte(v))
	return hex.EncodeToString(s[:])
}

func parseS3Location(raw string) (bucket, key, endpoint string, err error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", "", "", fmt.Errorf("s3 url is empty")
	}

	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		parsed, parseErr := url.Parse(u)
		if parseErr != nil {
			return "", "", "", fmt.Errorf("invalid s3 http url %q: %w", raw, parseErr)
		}
		path := strings.TrimPrefix(parsed.Path, "/")
		parts := strings.SplitN(path, "/", 2)
		bucket = strings.TrimSpace(parts[0])
		if bucket == "" {
			return "", "", "", fmt.Errorf("s3 bucket is empty in url %q", raw)
		}
		if len(parts) == 2 {
			key = strings.TrimPrefix(parts[1], "/")
		}
		endpoint = parsed.Scheme + "://" + parsed.Host
		return bucket, key, endpoint, nil
	}

	if !strings.HasPrefix(lower, "s3://") {
		return "", "", "", fmt.Errorf("s3 url must start with s3:// or http(s)://")
	}

	trimmed := strings.TrimPrefix(u, "s3://")
	parts := strings.SplitN(trimmed, "/", 2)
	bucket = strings.TrimSpace(parts[0])
	if bucket == "" {
		return "", "", "", fmt.Errorf("s3 bucket is empty in url %q", raw)
	}

	if len(parts) == 2 {
		key = strings.TrimPrefix(parts[1], "/")
	}

	return bucket, key, "", nil
}
