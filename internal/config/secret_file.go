package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	maxConfigFileSize = 1 << 20

	disallowedConfigFilePerms fs.FileMode = 0o027
)

type configFile interface {
	io.ReadCloser
	Stat() (fs.FileInfo, error)
}

type configRoot interface {
	open(name string) (configFile, error)
	Close() error
}

type osConfigRoot struct {
	*os.Root
}

func (r osConfigRoot) open(name string) (configFile, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open configuration file: %w", err)
	}
	return f, nil
}

func openConfigFromRoot(root configRoot, name string) (configFile, error) {
	f, openErr := root.open(name)
	closeErr := root.Close()
	switch {
	case openErr != nil:
		return nil, openErr
	case closeErr != nil:
		wrappedClose := fmt.Errorf("close configuration directory: %w", closeErr)
		if fileCloseErr := f.Close(); fileCloseErr != nil {
			return nil, errors.Join(wrappedClose, fmt.Errorf("close configuration file: %w", fileCloseErr))
		}
		return nil, wrappedClose
	default:
		return f, nil
	}
}

func defaultOpenConfigFile(path string) (configFile, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open configuration directory: %w", err)
	}
	return openConfigFromRoot(osConfigRoot{Root: root}, filepath.Base(path))
}

var openConfigFile = defaultOpenConfigFile

func readConfigFile(path string) ([]byte, error) {
	f, err := openConfigFile(path)
	if err != nil {
		return nil, err
	}
	data, readErr := readAdmittedFile(f)
	closeErr := f.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close configuration file: %w", closeErr)
	}
	return data, nil
}

func readAdmittedFile(f configFile) ([]byte, error) {
	info, statErr := f.Stat()
	if statErr != nil {
		return nil, fmt.Errorf("stat configuration file: %w", statErr)
	}
	mode := info.Mode()
	if !mode.IsRegular() {
		return nil, errors.New("configuration file is not a regular file")
	}
	if mode.Perm()&disallowedConfigFilePerms != 0 {
		return nil, errors.New("configuration file must not be group-writable or accessible by others")
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxConfigFileSize+1))
	if readErr != nil {
		return nil, fmt.Errorf("read configuration file: %w", readErr)
	}
	if len(data) > maxConfigFileSize {
		return nil, errors.New("configuration file exceeds the 1 MiB size limit")
	}
	return data, nil
}
