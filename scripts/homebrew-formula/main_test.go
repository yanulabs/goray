package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validSum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// normalizeLF makes golden comparisons independent of the checkout's line
// endings. A Windows checkout may still convert text files to CRLF even when
// .gitattributes asks for LF.
func normalizeLF(data []byte) []byte {
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
}

func readGolden(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return normalizeLF(data)
}

func TestParseChecksums(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    map[string]string
		wantErr string
	}{
		{
			name:  "valid",
			input: validSum + "  goray_0.3.1_linux_amd64.tar.gz\n",
			want:  map[string]string{"goray_0.3.1_linux_amd64.tar.gz": validSum},
		},
		{
			name:    "empty",
			input:   "\n",
			wantErr: "checksums file is empty",
		},
		{
			name:    "malformed line",
			input:   "not a checksum line\n",
			wantErr: "invalid checksum line",
		},
		{
			name:    "short digest",
			input:   "abc  goray_0.3.1_linux_amd64.tar.gz\n",
			wantErr: "invalid sha256",
		},
		{
			name:    "non-hex digest",
			input:   strings.Repeat("z", 64) + "  goray_0.3.1_linux_amd64.tar.gz\n",
			wantErr: "invalid sha256",
		},
		{
			name:    "duplicate",
			input:   validSum + "  goray_0.3.1_linux_amd64.tar.gz\n" + validSum + "  goray_0.3.1_linux_amd64.tar.gz\n",
			wantErr: "duplicate checksum",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseChecksums(strings.NewReader(test.input))
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(test.want) {
				t.Fatalf("got %d checksums, want %d", len(got), len(test.want))
			}
			for name, sum := range test.want {
				if got[name] != sum {
					t.Errorf("checksum[%q] = %q, want %q", name, got[name], sum)
				}
			}
		})
	}
}

func TestBuildFormulaData(t *testing.T) {
	t.Parallel()

	checksums := map[string]string{
		"goray_1.2.3_darwin_arm64.tar.gz": validSum,
		"goray_1.2.3_darwin_amd64.tar.gz": validSum,
		"goray_1.2.3_linux_arm64.tar.gz":  validSum,
		"goray_1.2.3_linux_amd64.tar.gz":  validSum,
	}
	data, err := buildFormulaData("v1.2.3", checksums)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantURL := "https://github.com/yanulabs/goray/releases/download/v1.2.3/goray_1.2.3_darwin_arm64.tar.gz"
	if data.MacOSArm.URL != wantURL {
		t.Errorf("MacOSArm.URL = %q, want %q", data.MacOSArm.URL, wantURL)
	}
	if data.MacOSArm.SHA256 != validSum {
		t.Errorf("MacOSArm.SHA256 = %q, want %q", data.MacOSArm.SHA256, validSum)
	}
	if data.MacOSIntel.URL == "" || data.LinuxArm.URL == "" || data.LinuxIntel.URL == "" {
		t.Error("expected every platform artifact to be populated")
	}
}

func TestBuildFormulaDataMissingArchive(t *testing.T) {
	t.Parallel()

	_, err := buildFormulaData("v1.2.3", map[string]string{
		"goray_1.2.3_darwin_arm64.tar.gz": validSum,
	})
	if err == nil || !strings.Contains(err.Error(), "missing checksum") {
		t.Fatalf("error = %v, want missing checksum", err)
	}
}

func TestRenderFormula(t *testing.T) {
	t.Parallel()

	checksumsFile, err := os.Open(filepath.Join("testdata", "checksums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer checksumsFile.Close()
	checksums, err := parseChecksums(checksumsFile)
	if err != nil {
		t.Fatal(err)
	}
	got, err := renderFormula("v0.3.1", checksums)
	if err != nil {
		t.Fatal(err)
	}
	want := readGolden(t, filepath.Join("testdata", "goray.rb"))
	if string(normalizeLF(got)) != string(want) {
		t.Fatalf("formula mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRun(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer
	err := run([]string{
		"-checksums", filepath.Join("testdata", "checksums.txt"),
		"-tag", "v0.3.1",
	}, &stdout)
	if err != nil {
		t.Fatal(err)
	}
	want := readGolden(t, filepath.Join("testdata", "goray.rb"))
	if string(normalizeLF(stdout.Bytes())) != string(want) {
		t.Fatalf("stdout does not match golden formula")
	}
}

func TestRunWritesFile(t *testing.T) {
	t.Parallel()

	outPath := filepath.Join(t.TempDir(), "goray.rb")
	err := run([]string{
		"-checksums", filepath.Join("testdata", "checksums.txt"),
		"-tag", "v0.3.1",
		"-out", outPath,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	want := readGolden(t, filepath.Join("testdata", "goray.rb"))
	if string(normalizeLF(got)) != string(want) {
		t.Fatalf("written formula does not match golden formula")
	}
}

func TestRunRequiresFlags(t *testing.T) {
	t.Parallel()

	err := run(nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "-checksums and -tag are required") {
		t.Fatalf("error = %v, want required flags error", err)
	}
}

func TestRunRejectsUnknownFlag(t *testing.T) {
	t.Parallel()

	if err := run([]string{"-unknown"}, io.Discard); err == nil {
		t.Fatal("expected an error for an unknown flag")
	}
}

func TestRunMissingChecksumsFile(t *testing.T) {
	t.Parallel()

	err := run([]string{"-checksums", "does-not-exist", "-tag", "v1.2.3"}, io.Discard)
	if err == nil {
		t.Fatal("expected an error for a missing checksums file")
	}
}
