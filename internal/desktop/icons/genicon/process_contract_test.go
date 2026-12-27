package main

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/stretchr/testify/require"
	"github.com/tc-hib/winres/version"
)

func TestGeniconProcessContract(t *testing.T) {
	if os.Getenv("JAVINIZER_GENICON_HELPER") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append([]string{"genicon"}, os.Args[i+1:]...)
				break
			}
		}
		flag.CommandLine = flag.NewFlagSet("genicon", flag.ExitOnError)
		main()
		os.Exit(0)
	}
	bad := filepath.Join(t.TempDir(), "bad.ico")
	require.NoError(t, os.WriteFile(bad, []byte("not an icon"), 0o600))
	type processCase struct {
		name, want, output string
		args               []string
		code               int
		machine            uint16
	}
	cases := []processCase{
		{"usage", "usage: genicon -ico FILE.ico -o FILE.syso [-arch amd64] [-version 1.2.3]\n", "", nil, 2, 0},
		{"missing output", "usage: genicon", "", []string{"-ico", "../javinizer.ico"}, 2, 0},
		{"flag error", "flag provided but not defined: -unknown\nUsage of genicon:", "", []string{"-unknown"}, 2, 0},
		{"missing flag value", "flag needs an argument: -ico", "", []string{"-ico"}, 2, 0},
		{"help", "Usage of genicon:", "", []string{"-h"}, 0, 0},
		{"open failure", "genicon: open ico:", "", []string{"-ico", filepath.Join(t.TempDir(), "missing.ico"), "-o", filepath.Join(t.TempDir(), "out.syso")}, 1, 0},
		{"malformed icon", "genicon: load ico:", "", []string{"-ico", bad, "-o", filepath.Join(t.TempDir(), "out.syso")}, 1, 0},
		{"unsupported architecture", "genicon: unsupported arch \"mips\" (want 386, amd64, or arm64)\n", "", []string{"-ico", "../javinizer.ico", "-o", filepath.Join(t.TempDir(), "out.syso"), "-arch", "mips"}, 2, 0},
		{"output directory", "genicon: create output:", "", []string{"-ico", "../javinizer.ico", "-o", t.TempDir()}, 1, 0},
	}
	for _, target := range []struct {
		name, arch string
		machine    uint16
	}{{"default", "", pe.IMAGE_FILE_MACHINE_AMD64}, {"386", "386", pe.IMAGE_FILE_MACHINE_I386}, {"amd64", "amd64", pe.IMAGE_FILE_MACHINE_AMD64}, {"arm64", "arm64", pe.IMAGE_FILE_MACHINE_ARM64}} {
		out := filepath.Join(t.TempDir(), "icon.syso")
		args := []string{"-ico", "../javinizer.ico", "-o", out}
		if target.arch != "" {
			args = append(args, "-arch", target.arch)
		}
		cases = append(cases, processCase{target.name, "", out, args, 0, target.machine})
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/dev/full"); err == nil {
			cases = append(cases, processCase{"actual write failure", "genicon: write syso:", "", []string{"-ico", "../javinizer.ico", "-o", "/dev/full"}, 1, 0})
		}
	}
	versioned := filepath.Join(t.TempDir(), "versioned.syso")
	cases = append(cases, processCase{"version details", "", versioned, []string{"-ico", "../javinizer.ico", "-o", versioned, "-version", "v1.8.7-rc.2"}, 0, pe.IMAGE_FILE_MACHINE_AMD64})
	origFlags := flag.CommandLine
	exe, err := os.Executable()
	require.NoError(t, err)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestGeniconProcessContract$", "--"}, tc.args...)...)
			cmd.Env = append(os.Environ(), "JAVINIZER_GENICON_HELPER=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if tc.code == 0 {
				require.NoError(t, err)
			} else {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit)
				require.Equal(t, tc.code, exit.ExitCode())
			}
			require.Empty(t, stdout.String())
			if tc.want == "" {
				require.Empty(t, stderr.String())
			} else {
				require.Contains(t, stderr.String(), tc.want)
			}
			if tc.name == "actual write failure" {
				require.Contains(t, stderr.String(), "no space left on device")
			}
			require.Same(t, origFlags, flag.CommandLine)
			require.Nil(t, flag.CommandLine.Lookup("ico"))
			if tc.output != "" {
				assertIconObject(t, tc.output, tc.machine)
				if tc.name == "version details" {
					assertVersionDetails(t, tc.output, "1.8.7-rc.2", []uint16{1, 8, 7, 0})
				} else {
					assertVersionDetails(t, tc.output, "0.0.0", []uint16{0, 0, 0, 0})
				}
			}
		})
	}
}

func assertVersionDetails(t *testing.T, path, text string, numbers []uint16) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	utf16le := func(s string) []byte {
		var b []byte
		for _, u := range utf16.Encode([]rune(s)) {
			b = binary.LittleEndian.AppendUint16(b, u)
		}
		return b
	}
	at := bytes.Index(data, utf16le("VS_VERSION_INFO"))
	require.GreaterOrEqual(t, at, 6)
	block := data[at-6:]
	block = block[:binary.LittleEndian.Uint16(block)]
	info, err := version.FromBytes(block)
	require.NoError(t, err)
	require.Equal(t, numbers, info.FileVersion[:])
	require.Equal(t, numbers, info.ProductVersion[:])
	require.Equal(t, version.StringTable{
		version.ProductName:     "Javinizer",
		version.FileDescription: "Javinizer",
		version.CompanyName:     "Javinizer contributors",
		version.LegalCopyright:  "Copyright (c) Javinizer contributors. MIT License.",
		version.ProductVersion:  text,
		version.FileVersion:     text,
	}, *info.Table()[version.LangDefault])
}

func assertIconObject(t *testing.T, path string, machine uint16) {
	t.Helper()
	obj, err := pe.Open(path)
	require.NoError(t, err)
	defer func() { _ = obj.Close() }()
	require.Equal(t, machine, obj.Machine)
	sec := obj.Section(".rsrc")
	require.NotNil(t, sec)
	data, err := sec.Data()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), 16)
	entries := int(binary.LittleEndian.Uint16(data[12:14])) + int(binary.LittleEndian.Uint16(data[14:16]))
	found := false
	for i := 0; i < entries; i++ {
		off := 16 + i*8
		require.GreaterOrEqual(t, len(data), off+8)
		if binary.LittleEndian.Uint32(data[off:off+4]) != 14 {
			continue
		}
		dir := int(binary.LittleEndian.Uint32(data[off+4:off+8]) & 0x7fffffff)
		require.GreaterOrEqual(t, len(data), dir+24)
		require.Equal(t, uint16(0), binary.LittleEndian.Uint16(data[dir+12:dir+14]))
		require.Equal(t, uint16(1), binary.LittleEndian.Uint16(data[dir+14:dir+16]))
		require.Equal(t, uint32(3), binary.LittleEndian.Uint32(data[dir+16:dir+20]))
		found = true
	}
	require.True(t, found)
}
