package gotdconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const pendingQRConfig = ".config.pending"

var (
	errQRDestination = errors.New("--config must name a YAML file inside a new directory with an existing parent")
	errQRPathExists  = errors.New("QR login destination directory already exists; choose a new directory")
	errQRPrivateDir  = errors.New("could not create a private QR login directory on this filesystem")
	errQRPublish     = errors.New("could not save the QR login configuration and session")
	errQRCleanup     = errors.New("could not clean up the new QR login directory; inspect it before removing any files")
)

type qrDestination struct {
	root        *os.Root
	path        string
	configName  string
	sessionName string
	configData  []byte
}

func reserveQRDestination(path string, account Account) (*qrDestination, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".yaml" && ext != ".yml" {
		return nil, errQRDestination
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, errQRDestination
	}
	dir, name := filepath.Dir(path), filepath.Base(path)
	if dir == filepath.Dir(dir) || !filepath.IsLocal(name) {
		return nil, errQRDestination
	}
	keychain := false
	cfg := config{Default: account, Keychain: &keychain}
	_, sessionPath, err := cfg.selectAccount(path, "default")
	if err != nil {
		return nil, errQRDestination
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, errQRPublish
	}
	if err := mkdirQRPrivate(dir); err != nil {
		clear(data)
		if errors.Is(err, os.ErrExist) {
			return nil, errQRPathExists
		}
		return nil, errQRPrivateDir
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		clear(data)
		return nil, errors.Join(errQRPrivateDir, removeQRDir(dir, nil))
	}
	return &qrDestination{
		root: root, path: dir, configName: name,
		sessionName: filepath.Base(sessionPath), configData: data,
	}, nil
}

func (d *qrDestination) close(rollback bool) error {
	clear(d.configData)
	if !rollback {
		_ = d.root.Close()
		return nil
	}
	owned, err := d.root.Stat(".")
	_ = d.root.Close()
	if err != nil {
		return errQRCleanup
	}
	return removeQRDir(d.path, owned)
}

func removeQRDir(path string, owned os.FileInfo) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || (owned != nil && !os.SameFile(owned, info)) {
		return errQRCleanup
	}
	// Removing only the empty directory preserves files we did not create.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errQRCleanup
	}
	return nil
}

func (d *qrDestination) publish(ctx context.Context, data []byte) (err error) {
	var created []string
	defer func() {
		if err != nil {
			for _, name := range created {
				if removeErr := d.root.Remove(name); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					err = errors.Join(err, errQRCleanup)
				}
			}
		}
	}()
	files := []struct {
		name string
		data []byte
	}{
		{d.sessionName, data},
		{pendingQRConfig, d.configData},
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return qrLoginFailure(err)
		}
		f, err := d.root.OpenFile(file.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return errQRPublish
		}
		created = append(created, file.name)
		_, writeErr := f.Write(file.data)
		syncErr := f.Sync()
		if closeErr := f.Close(); writeErr != nil || syncErr != nil || closeErr != nil {
			return errQRPublish
		}
	}
	if err := ctx.Err(); err != nil {
		return qrLoginFailure(err)
	}
	// Publish only the complete configuration. A hard link fails if the name exists.
	if err := d.root.Link(pendingQRConfig, d.configName); err != nil {
		return errQRPublish
	}
	created = append(created, d.configName)
	if err := d.root.Remove(pendingQRConfig); err != nil {
		return errQRPublish
	}
	return nil
}
