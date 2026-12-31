package bootstrap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/atomicfile"
)

const k0sBackupConfig = "k0s.yaml"

// k0s restore reads the storage type from the archive's k0s.yaml alone and takes etcd without
// one, while a --single controller runs on kine:
// https://github.com/k0sproject/k0s/blob/v1.37.4%2Bk0s.0/internal/backup/manager_unix.go#L153
func nameK0sStorage(path string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	unzipped, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	rewritten, w := io.Pipe()
	defer rewritten.Close()
	go func() {
		zipped := gzip.NewWriter(w)
		err := copyK0sBackup(tar.NewWriter(zipped), tar.NewReader(unzipped))
		if err == nil {
			_, err = io.Copy(io.Discard, unzipped)
		}
		w.CloseWithError(errors.Join(err, zipped.Close()))
	}()
	if err := atomicfile.Copy(path, rewritten, 0o600); err != nil {
		return fmt.Errorf("rewrite %s: %w", path, err)
	}
	return nil
}

func copyK0sBackup(out *tar.Writer, in *tar.Reader) error {
	found := false
	for {
		header, err := in.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		var body io.Reader = in
		if header.Name == k0sBackupConfig {
			found = true
			config, err := io.ReadAll(in)
			if err != nil {
				return err
			}
			if config, err = withK0sStorage(config); err != nil {
				return err
			}
			header.Size = int64(len(config))
			body = bytes.NewReader(config)
		}
		if err := out.WriteHeader(header); err != nil {
			return err
		}
		if _, err := io.Copy(out, body); err != nil {
			return err
		}
	}
	if !found {
		return errors.New("it holds no " + k0sBackupConfig)
	}
	return out.Close()
}

func withK0sStorage(config []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(config, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", k0sBackupConfig, err)
	}
	if len(doc.Content) == 0 {
		return nil, errors.New(k0sBackupConfig + " is empty")
	}
	root := doc.Content[0]
	spec := yamlValue(root, "spec")
	if spec != nil && yamlValue(spec, "storage") != nil {
		return config, nil
	}
	var kine yaml.Node
	if err := yaml.Unmarshal([]byte("spec:\n  storage:\n    type: kine\n"), &kine); err != nil {
		return nil, err
	}
	switch added := kine.Content[0].Content; {
	case root.Kind != yaml.MappingNode:
		return nil, errors.New(k0sBackupConfig + " is not a k0s config")
	case spec == nil:
		root.Content = append(root.Content, added...)
	case spec.Kind == yaml.MappingNode:
		spec.Content = append(spec.Content, added[1].Content...)
	case spec.Tag == "!!null":
		*spec = *added[1]
	default:
		return nil, errors.New(k0sBackupConfig + " is not a k0s config")
	}
	return yaml.Marshal(&doc)
}

func yamlValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

const (
	k0sDatabase       = "db/state.db"
	k0sBackupDatabase = "kine-state-backup.db"
)

// k0s restore copies over what is there, so SQLite's log and the manifests a newer k0s wrote would stay:
// https://github.com/k0sproject/k0s/blob/v1.37.4%2Bk0s.0/internal/backup/sqlitedb_unix.go
// https://github.com/k0sproject/k0s/blob/v1.37.4%2Bk0s.0/internal/backup/filesystem_unix.go
func clearK0sState(dir string) error {
	for _, name := range []string{k0sDatabase + "-wal", k0sDatabase + "-shm", "manifests"} {
		if _, err := removeK0sTree(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// k0s logs a failed copy of the database and still exits 0:
// https://github.com/k0sproject/k0s/blob/v1.37.4%2Bk0s.0/internal/backup/sqlitedb_unix.go
func k0sDatabaseRestored(dir, archive string) error {
	want, err := backupDatabaseSum(archive)
	if err != nil {
		return fmt.Errorf("read %s: %w", archive, err)
	}
	db, err := os.Open(filepath.Join(dir, k0sDatabase))
	if err != nil {
		return err
	}
	defer db.Close()
	got := sha256.New()
	if _, err := io.Copy(got, db); err != nil {
		return err
	}
	if !bytes.Equal(got.Sum(nil), want) {
		return fmt.Errorf("k0s did not restore its database from %s", archive)
	}
	return nil
}

func backupDatabaseSum(archive string) ([]byte, error) {
	in, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	unzipped, err := gzip.NewReader(in)
	if err != nil {
		return nil, err
	}
	for files := tar.NewReader(unzipped); ; {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("it holds no " + k0sBackupDatabase)
		}
		if err != nil {
			return nil, err
		}
		if header.Name != k0sBackupDatabase {
			continue
		}
		sum := sha256.New()
		if _, err := io.Copy(sum, files); err != nil {
			return nil, err
		}
		return sum.Sum(nil), nil
	}
}
