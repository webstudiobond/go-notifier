package config

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

type mockFileInfo struct {
	mode fs.FileMode
}

func (info mockFileInfo) Name() string       { return "notifier_config" }
func (info mockFileInfo) Size() int64        { return 0 }
func (info mockFileInfo) Mode() fs.FileMode  { return info.mode }
func (info mockFileInfo) ModTime() time.Time { return time.Time{} }
func (info mockFileInfo) IsDir() bool        { return false }
func (info mockFileInfo) Sys() any           { return nil }

type mockConfigFile struct {
	closeErr error
	readErr  error
	statErr  error
	reader   io.Reader
	info     fs.FileInfo
}

func (m *mockConfigFile) Read(p []byte) (int, error) {
	if m.readErr != nil {
		return 0, m.readErr
	}
	return m.reader.Read(p)
}

func (m *mockConfigFile) Close() error {
	return m.closeErr
}

func (m *mockConfigFile) Stat() (fs.FileInfo, error) {
	return m.info, m.statErr
}

var mockFile *mockConfigFile

func openMockConfigFile(_ string) (configFile, error) {
	return mockFile, nil
}

func useMockConfigFile(t *testing.T, file *mockConfigFile) {
	t.Helper()
	original := openConfigFile
	openConfigFile = openMockConfigFile
	mockFile = file
	t.Cleanup(func() {
		openConfigFile = original
		mockFile = nil
	})
}

func newMockConfigFile(content string) *mockConfigFile {
	return &mockConfigFile{
		reader: strings.NewReader(content),
		info:   mockFileInfo{mode: 0o600},
	}
}

func TestReadConfigFile_MissingFile(t *testing.T) {
	_, err := readConfigFile(filepath.Join(t.TempDir(), "notifier_config"))
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected a not-exist error, got %v", err)
	}
	if !strings.HasPrefix(err.Error(), "open configuration file:") {
		t.Fatalf("expected an open failure, got %v", err)
	}
}

func TestReadConfigFile_MissingDirectory(t *testing.T) {
	_, err := readConfigFile(filepath.Join(t.TempDir(), "missing", "notifier_config"))
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected a not-exist error, got %v", err)
	}
	if !strings.HasPrefix(err.Error(), "open configuration directory:") {
		t.Fatalf("expected a directory failure, got %v", err)
	}
}

func TestReadConfigFile_RejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := writeConfig(t, smtpOnlyJSON, 0o600)
	if err := os.Symlink(outside, filepath.Join(root, "notifier_config")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	_, err := readConfigFile(filepath.Join(root, "notifier_config"))
	if err == nil || !strings.HasPrefix(err.Error(), "open configuration file:") {
		t.Fatalf("expected the escaping symlink to be refused, got %v", err)
	}
}

func TestReadConfigFile_NotRegularFile(t *testing.T) {
	_, err := readConfigFile(t.TempDir())
	if err == nil || err.Error() != "configuration file is not a regular file" {
		t.Fatalf("expected a regular file check failure, got %v", err)
	}
}

func TestReadConfigFile_Permissions(t *testing.T) {
	allowed := []fs.FileMode{0o400, 0o440, 0o600, 0o640}
	for _, mode := range allowed {
		t.Run(mode.String(), func(t *testing.T) {
			data, err := readConfigFile(writeConfig(t, smtpOnlyJSON, mode))
			if err != nil {
				t.Fatalf("expected mode %v to be accepted, got %v", mode, err)
			}
			assertEqual(t, "data", string(data), smtpOnlyJSON)
		})
	}

	rejected := []fs.FileMode{0o404, 0o444, 0o600 | 0o020, 0o644, 0o660, 0o666}
	for _, mode := range rejected {
		t.Run(mode.String(), func(t *testing.T) {
			_, err := readConfigFile(writeConfig(t, smtpOnlyJSON, mode))
			if err == nil || err.Error() != "configuration file must not be group-writable or accessible by others" {
				t.Fatalf("expected mode %v to be rejected, got %v", mode, err)
			}
		})
	}
}

func TestReadConfigFile_SizeLimit(t *testing.T) {
	atLimit := "{}" + strings.Repeat(" ", maxConfigFileSize-2)
	data, err := readConfigFile(writeConfig(t, atLimit, 0o600))
	if err != nil {
		t.Fatalf("expected a file at the size limit to be read, got %v", err)
	}
	assertEqual(t, "size", len(data), maxConfigFileSize)

	_, err = readConfigFile(writeConfig(t, atLimit+" ", 0o600))
	if err == nil || err.Error() != "configuration file exceeds the 1 MiB size limit" {
		t.Fatalf("expected the size limit error, got %v", err)
	}
}

func TestReadAdmittedFile_MockErrors(t *testing.T) {
	tests := []struct {
		name    string
		file    *mockConfigFile
		wantErr string
	}{
		{name: "stat failure", file: &mockConfigFile{statErr: errors.New("stat broken")}, wantErr: "stat configuration file: stat broken"},
		{name: "read failure", file: &mockConfigFile{
			reader: iotest.ErrReader(errors.New("read broken")),
			info:   mockFileInfo{mode: 0o600},
		}, wantErr: "read configuration file: read broken"},
		{name: "close failure", file: &mockConfigFile{
			reader:   bytes.NewReader([]byte(smtpOnlyJSON)),
			closeErr: errors.New("close broken"),
			info:     mockFileInfo{mode: 0o600},
		}, wantErr: "close configuration file: close broken"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useMockConfigFile(t, tt.file)

			_, err := readConfigFile(filepath.Join(t.TempDir(), "notifier_config"))
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("expected %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestReadAdmittedFile_MockAdmission(t *testing.T) {
	useMockConfigFile(t, newMockConfigFile(smtpOnlyJSON))
	data, err := readConfigFile(filepath.Join(t.TempDir(), "notifier_config"))
	if err != nil {
		t.Fatalf("expected the mock file to be read, got %v", err)
	}
	assertEqual(t, "data", string(data), smtpOnlyJSON)

	useMockConfigFile(t, func() *mockConfigFile {
		file := newMockConfigFile("")
		file.info = mockFileInfo{mode: fs.ModeDir | 0o755}
		return file
	}())
	_, err = readConfigFile(filepath.Join(t.TempDir(), "notifier_config"))
	if err == nil || err.Error() != "configuration file is not a regular file" {
		t.Fatalf("expected the directory mode to be rejected, got %v", err)
	}
}

type mockConfigRoot struct {
	file     configFile
	openErr  error
	closeErr error
}

func (r mockConfigRoot) open(_ string) (configFile, error) {
	return r.file, r.openErr
}

func (r mockConfigRoot) Close() error {
	return r.closeErr
}

func TestOpenConfigFromRoot_CloseErrors(t *testing.T) {
	tests := []struct {
		name         string
		rootCloseErr error
		fileCloseErr error
		wantErr      string
		wantFileErr  string
	}{
		{
			name:         "root close error closes file cleanly",
			rootCloseErr: errors.New("root close broken"),
			wantErr:      "close configuration directory: root close broken",
		},
		{
			name:         "root and file close errors are joined",
			rootCloseErr: errors.New("root close broken"),
			fileCloseErr: errors.New("file close broken"),
			wantErr:      "close configuration directory: root close broken",
			wantFileErr:  "close configuration file: file close broken",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := &mockConfigFile{
				reader:   strings.NewReader(smtpOnlyJSON),
				info:     mockFileInfo{mode: 0o600},
				closeErr: tt.fileCloseErr,
			}
			_, err := openConfigFromRoot(mockConfigRoot{file: file, closeErr: tt.rootCloseErr}, "notifier_config")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
			if tt.wantFileErr != "" && !strings.Contains(err.Error(), tt.wantFileErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantFileErr, err)
			}
		})
	}
}
