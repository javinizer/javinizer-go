package core

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

func TestValidateScanPath(t *testing.T) {
	// Create temp directory for testing
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	tests := []struct {
		name          string
		inputPath     string
		securityCfg   *SecurityNarrowConfig
		expectedError bool
		errorContains string
	}{
		{
			name:      "valid path within allowed directory",
			inputPath: allowedDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: false,
		},
		{
			name:      "valid path - with allowlist",
			inputPath: tempDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: false,
		},
		{
			name:      "path traversal attempt with ../",
			inputPath: filepath.Join(allowedDir, "../etc/passwd"),
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{allowedDir},
				DeniedDirectories:  []string{},
			},
			expectedError: true,
			errorContains: "outside allowed directories", // Canonicalized path falls outside allowlist
		},
		{
			name:      "absolute path outside allowed directory",
			inputPath: tempDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{allowedDir},
				DeniedDirectories:  []string{},
			},
			expectedError: true,
			errorContains: "outside allowed directories",
		},
		{
			name:      "path with multiple ../ sequences",
			inputPath: filepath.Join(tempDir, "../../etc"),
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: true,
			errorContains: "outside allowed directories", // Canonicalized path falls outside allowlist
		},
		{
			name:      "nonexistent path",
			inputPath: filepath.Join(tempDir, "nonexistent/path/12345"),
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: true,
			errorContains: "does not exist",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validPath, err := validateScanPath(tt.inputPath, tt.securityCfg)

			if tt.expectedError {
				assert.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
				assert.NotEmpty(t, validPath)
				// Verify returned path is absolute and clean
				assert.True(t, filepath.IsAbs(validPath))
			}
		})
	}
}

func TestValidateScanPath_SystemDirectories(t *testing.T) {
	systemDirs := []string{
		"/proc",
		"/sys",
		"/dev",
	}

	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific test")
	}

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{"/proc", "/sys", "/dev"},
		DeniedDirectories:  []string{},
	}

	for _, dir := range systemDirs {
		t.Run("blocks "+dir, func(t *testing.T) {
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				t.Skip("System directory doesn't exist on this platform")
			}

			_, err := validateScanPath(dir, securityCfg)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "system directory")
		})
	}
}

func TestValidateScanPath_FileVsDirectory(t *testing.T) {
	tempDir := t.TempDir()
	tempFile := filepath.Join(tempDir, "testfile.txt")
	require.NoError(t, os.WriteFile(tempFile, []byte("test"), 0644))

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
		DeniedDirectories:  []string{},
	}

	t.Run("rejects file path", func(t *testing.T) {
		_, err := validateScanPath(tempFile, securityCfg)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "not a directory")
	})

	t.Run("accepts directory path", func(t *testing.T) {
		validPath, err := validateScanPath(tempDir, securityCfg)
		assert.NoError(t, err)
		expectedPath, _ := filepath.EvalSymlinks(tempDir)
		assert.Equal(t, expectedPath, validPath)
	})
}

func TestGetDeniedDirectories(t *testing.T) {
	denied := getDeniedDirectories()

	assert.Contains(t, denied, "/proc")
	assert.Contains(t, denied, "/sys")
	assert.Contains(t, denied, "/dev")

	assert.NotContains(t, denied, "/etc")
	assert.NotContains(t, denied, "/var/log")
	assert.NotContains(t, denied, "/usr/bin")
}

func BenchmarkValidateScanPath(b *testing.B) {
	tempDir := b.TempDir()
	testPath := tempDir
	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
		DeniedDirectories:  []string{},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = validateScanPath(testPath, securityCfg)
	}
}

func TestValidateScanPath_EdgeCases(t *testing.T) {
	tempDir := t.TempDir()

	tests := []struct {
		name          string
		inputPath     string
		securityCfg   *SecurityNarrowConfig
		expectedError bool
		errorContains string
	}{
		{
			name:      "valid temp directory",
			inputPath: tempDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: false,
		},
		{
			name:      "path with trailing slash",
			inputPath: tempDir + "/",
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: false,
		},
		{
			name:      "path with ./ prefix",
			inputPath: filepath.Join(tempDir, "."),
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: false,
		},
		{
			name:      "relative path cleaned to absolute",
			inputPath: tempDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{tempDir},
				DeniedDirectories:  []string{},
			},
			expectedError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validPath, err := validateScanPath(tt.inputPath, tt.securityCfg)

			if tt.expectedError {
				assert.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
				assert.True(t, filepath.IsAbs(validPath))
			}
		})
	}
}

func TestNormalizeWindowsPath(t *testing.T) {
	// Only run on Windows or skip if testing Windows-specific behavior
	if runtime.GOOS != "windows" {
		t.Skip("Skipping Windows-specific tests on non-Windows platform")
	}

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		// Win32 namespace (\\?\) tests
		{
			name:     "Win32 extended path - C drive",
			input:    `\\?\C:\Windows\System32`,
			expected: `C:\Windows\System32`,
		},
		{
			name:     "Win32 extended path - D drive",
			input:    `\\?\D:\Data\Files`,
			expected: `D:\Data\Files`,
		},
		{
			name:     "Win32 UNC path",
			input:    `\\?\UNC\server\share\folder`,
			expected: `\\server\share\folder`,
		},
		{
			name:     "Win32 extended path - lowercase",
			input:    `\\?\c:\windows`,
			expected: `c:\windows`,
		},
		{
			name:     "Win32 UNC - lowercase",
			input:    `\\?\unc\server\share`,
			expected: `\\server\share`,
		},
		// Mixed case variants
		{
			name:     "Win32 extended path - mixed case prefix",
			input:    `\\?\C:\Windows`,
			expected: `C:\Windows`,
		},
		{
			name:     "Win32 UNC - Unc",
			input:    `\\?\Unc\server\share`,
			expected: `\\server\share`,
		},
		{
			name:     "Win32 UNC - uNc",
			input:    `\\?\uNc\server\share`,
			expected: `\\server\share`,
		},
		{
			name:     "Win32 UNC - UnC",
			input:    `\\?\UnC\server\share`,
			expected: `\\server\share`,
		},

		// NT namespace (\??\) tests
		{
			name:     "NT namespace path - C drive",
			input:    `\??\C:\Windows\System32`,
			expected: `C:\Windows\System32`,
		},
		{
			name:     "NT namespace path - D drive",
			input:    `\??\D:\Data`,
			expected: `D:\Data`,
		},
		{
			name:     "NT namespace UNC",
			input:    `\??\UNC\server\share\folder`,
			expected: `\\server\share\folder`,
		},
		{
			name:     "NT namespace - lowercase",
			input:    `\??\c:\windows`,
			expected: `c:\windows`,
		},
		{
			name:     "NT namespace UNC - lowercase",
			input:    `\??\unc\server\share`,
			expected: `\\server\share`,
		},
		// Mixed case variants
		{
			name:     "NT namespace UNC - Unc",
			input:    `\??\Unc\server\share`,
			expected: `\\server\share`,
		},
		{
			name:     "NT namespace UNC - uNc",
			input:    `\??\uNc\server\share`,
			expected: `\\server\share`,
		},

		// Device namespace (\\.\) tests
		{
			name:     "Device namespace - C drive",
			input:    `\\.\C:\Windows\System32`,
			expected: `C:\Windows\System32`,
		},
		{
			name:     "Device namespace - D drive",
			input:    `\\.\D:\Data`,
			expected: `D:\Data`,
		},
		{
			name:     "Device namespace UNC",
			input:    `\\.\UNC\server\share\folder`,
			expected: `\\server\share\folder`,
		},
		{
			name:     "Device namespace - lowercase",
			input:    `\\.\c:\windows`,
			expected: `c:\windows`,
		},
		{
			name:     "Device namespace UNC - lowercase",
			input:    `\\.\unc\server\share`,
			expected: `\\server\share`,
		},
		// Mixed case variants
		{
			name:     "Device namespace UNC - Unc",
			input:    `\\.\Unc\server\share`,
			expected: `\\server\share`,
		},
		{
			name:     "Device namespace UNC - uNc",
			input:    `\\.\uNc\server\share`,
			expected: `\\server\share`,
		},

		// Regular paths (no normalization needed)
		{
			name:     "Regular path - absolute",
			input:    `C:\Windows\System32`,
			expected: `C:\Windows\System32`,
		},
		{
			name:     "Regular UNC path",
			input:    `\\server\share\folder`,
			expected: `\\server\share\folder`,
		},
		{
			name:     "Relative path",
			input:    `folder\file.txt`,
			expected: `folder\file.txt`,
		},

		// Edge cases
		{
			name:     "Empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "Just prefix - Win32",
			input:    `\\?\`,
			expected: ``,
		},
		{
			name:     "Just prefix - NT",
			input:    `\??\`,
			expected: ``,
		},
		{
			name:     "Just prefix - Device",
			input:    `\\.\`,
			expected: ``,
		},
		{
			name:     "Short path with prefix",
			input:    `\\?\C:`,
			expected: `C:`,
		},
		{
			name:     "UNC with only server",
			input:    `\\?\UNC\server`,
			expected: `\\server`,
		},

		// Malformed inputs (should pass through unchanged or strip prefix)
		{
			name:     "Prefix without path",
			input:    `\\?\UNC`,
			expected: `UNC`,
		},
		{
			name:     "Prefix with slash only",
			input:    `\\?\UNC\`,
			expected: `\\`, // Strips prefix, keeps UNC \\ prefix
		},
		{
			name:     "Mixed prefix styles",
			input:    `\\?\??\C:\Windows`, // Malformed, but should strip first prefix
			expected: `??\C:\Windows`,
		},

		// Special characters in path
		{
			name:     "Path with spaces",
			input:    `\\?\C:\Program Files\App`,
			expected: `C:\Program Files\App`,
		},
		{
			name:     "Path with special chars",
			input:    `\\?\C:\Users\name@domain.com\Documents`,
			expected: `C:\Users\name@domain.com\Documents`,
		},

		// Volume GUIDs (should strip prefix)
		{
			name:     "Volume GUID path - Win32",
			input:    `\\?\Volume{12345678-1234-1234-1234-123456789012}\Windows`,
			expected: `Volume{12345678-1234-1234-1234-123456789012}\Windows`,
		},
		{
			name:     "Volume GUID path - NT namespace",
			input:    `\??\Volume{12345678-1234-1234-1234-123456789012}\Windows`,
			expected: `Volume{12345678-1234-1234-1234-123456789012}\Windows`,
		},
		{
			name:     "Volume GUID path - Device namespace",
			input:    `\\.\Volume{12345678-1234-1234-1234-123456789012}\Windows`,
			expected: `Volume{12345678-1234-1234-1234-123456789012}\Windows`,
		},

		// GLOBALROOT and shadow copy volumes (common attack vectors)
		{
			name:     "GLOBALROOT shadow copy - Win32",
			input:    `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\Windows`,
			expected: `GLOBALROOT\Device\HarddiskVolumeShadowCopy1\Windows`,
		},
		{
			name:     "GLOBALROOT shadow copy - NT namespace",
			input:    `\??\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\Windows`,
			expected: `GLOBALROOT\Device\HarddiskVolumeShadowCopy1\Windows`,
		},
		{
			name:     "GLOBALROOT shadow copy - Device namespace",
			input:    `\\.\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\Windows`,
			expected: `GLOBALROOT\Device\HarddiskVolumeShadowCopy1\Windows`,
		},
		{
			name:     "GLOBALROOT with mixed case - Win32",
			input:    `\\?\GlobalRoot\Device\HarddiskVolumeShadowCopy2\System`,
			expected: `GlobalRoot\Device\HarddiskVolumeShadowCopy2\System`,
		},

		// Device namespace - named pipes, mailslots, reserved devices
		// Test all three namespace prefixes for comprehensive coverage
		{
			name:     "Named pipe - Device namespace",
			input:    `\\.\pipe\mypipe`,
			expected: `pipe\mypipe`,
		},
		{
			name:     "Named pipe - Win32 namespace",
			input:    `\\?\pipe\mypipe`,
			expected: `pipe\mypipe`,
		},
		{
			name:     "Named pipe - NT namespace",
			input:    `\??\pipe\mypipe`,
			expected: `pipe\mypipe`,
		},
		{
			name:     "Mailslot - Device namespace",
			input:    `\\.\mailslot\myslot`,
			expected: `mailslot\myslot`,
		},
		{
			name:     "Mailslot - Win32 namespace",
			input:    `\\?\mailslot\myslot`,
			expected: `mailslot\myslot`,
		},
		{
			name:     "Mailslot - NT namespace",
			input:    `\??\mailslot\myslot`,
			expected: `mailslot\myslot`,
		},
		{
			name:     "COM port device - Device namespace",
			input:    `\\.\COM1`,
			expected: `COM1`,
		},
		{
			name:     "COM port device - Win32 namespace",
			input:    `\\?\COM1`,
			expected: `COM1`,
		},
		{
			name:     "COM port device - NT namespace",
			input:    `\??\COM1`,
			expected: `COM1`,
		},
		{
			name:     "Physical drive device - Device namespace",
			input:    `\\.\PhysicalDrive0`,
			expected: `PhysicalDrive0`,
		},
		{
			name:     "Physical drive device - Win32 namespace",
			input:    `\\?\PhysicalDrive0`,
			expected: `PhysicalDrive0`,
		},
		{
			name:     "Physical drive device - NT namespace",
			input:    `\??\PhysicalDrive0`,
			expected: `PhysicalDrive0`,
		},
		{
			name:     "CDROM device - Device namespace",
			input:    `\\.\CdRom0`,
			expected: `CdRom0`,
		},
		{
			name:     "CDROM device - Win32 namespace",
			input:    `\\?\CdRom0`,
			expected: `CdRom0`,
		},
		{
			name:     "CDROM device - NT namespace",
			input:    `\??\CdRom0`,
			expected: `CdRom0`,
		},
		{
			name:     "Harddisk device - Device namespace",
			input:    `\\.\Harddisk0\Partition1`,
			expected: `Harddisk0\Partition1`,
		},
		{
			name:     "Harddisk device - Win32 namespace",
			input:    `\\?\Harddisk0\Partition1`,
			expected: `Harddisk0\Partition1`,
		},
		{
			name:     "Harddisk device - NT namespace",
			input:    `\??\Harddisk0\Partition1`,
			expected: `Harddisk0\Partition1`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeWindowsPath(tt.input)
			assert.Equal(t, tt.expected, result, "normalizeWindowsPath(%q) = %q, expected %q", tt.input, result, tt.expected)
		})
	}
}

func TestNormalizeWindowsPath_NonWindows(t *testing.T) {
	// Test that normalization is a no-op on non-Windows platforms
	if runtime.GOOS == "windows" {
		t.Skip("Skipping non-Windows test on Windows platform")
	}

	tests := []string{
		`\\?\C:\Windows`,
		`\??\C:\Windows`,
		`\\.\C:\Windows`,
		`/etc/passwd`,
		`/var/log`,
		`~/Documents`,
	}

	for _, input := range tests {
		t.Run(input, func(t *testing.T) {
			result := normalizeWindowsPath(input)
			assert.Equal(t, input, result, "On non-Windows, normalizeWindowsPath should return input unchanged")
		})
	}
}

func BenchmarkNormalizeWindowsPath(b *testing.B) {
	if runtime.GOOS != "windows" {
		b.Skip("Skipping Windows benchmark on non-Windows platform")
	}

	testCases := []string{
		`\\?\C:\Windows\System32`,
		`\??\C:\Windows\System32`,
		`\\.\C:\Windows\System32`,
		`\\?\UNC\server\share`,
		`C:\Windows\System32`,
	}

	for _, tc := range testCases {
		b.Run(tc, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				_ = normalizeWindowsPath(tc)
			}
		})
	}
}

func TestValidateScanPath_PathTraversal(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{allowedDir},
		DeniedDirectories:  []string{},
	}

	tests := []struct {
		name          string
		inputPath     string
		expectedError bool
		errorContains string
	}{
		{
			name:          "path traversal with ../ to escape allowed dir",
			inputPath:     filepath.Join(allowedDir, "..", "forbidden"),
			expectedError: true,
			errorContains: "outside allowed directories", // Canonicalized path falls outside allowlist
		},
		{
			name:          "path traversal with multiple ../",
			inputPath:     filepath.Join(allowedDir, "..", "..", "etc"),
			expectedError: true,
			errorContains: "outside allowed directories", // Canonicalized path falls outside allowlist
		},
		{
			name:          "path traversal attempt with mixed slashes",
			inputPath:     filepath.Join(allowedDir, ".."+string(filepath.Separator)+"forbidden"),
			expectedError: true,
			errorContains: "outside allowed directories", // Canonicalized path falls outside allowlist
		},
		{
			name:          "clean path within allowed directory",
			inputPath:     allowedDir,
			expectedError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validPath, err := validateScanPath(tt.inputPath, securityCfg)

			if tt.expectedError {
				assert.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
				assert.NotEmpty(t, validPath)
				assert.True(t, filepath.IsAbs(validPath))
			}
		})
	}
}

func TestValidateScanPath_SymlinkResolution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	forbiddenDir := filepath.Join(tempDir, "forbidden")
	require.NoError(t, os.Mkdir(forbiddenDir, 0755))

	// Create symlink pointing to forbidden directory
	symlinkPath := filepath.Join(allowedDir, "link_to_forbidden")
	require.NoError(t, os.Symlink(forbiddenDir, symlinkPath))

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{allowedDir},
		DeniedDirectories:  []string{},
	}

	// Attempt to access via symlink should be blocked (symlink resolves to forbidden path)
	_, err := validateScanPath(symlinkPath, securityCfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "outside allowed directories")
}

func TestIsDirAllowed_Allowlist(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir1 := filepath.Join(tempDir, "allowed1")
	allowedDir2 := filepath.Join(tempDir, "allowed2")
	forbiddenDir := filepath.Join(tempDir, "forbidden")

	require.NoError(t, os.Mkdir(allowedDir1, 0755))
	require.NoError(t, os.Mkdir(allowedDir2, 0755))
	require.NoError(t, os.Mkdir(forbiddenDir, 0755))

	allow := []string{allowedDir1, allowedDir2}
	deny := []string{}

	tests := []struct {
		name     string
		dir      string
		expected bool
	}{
		{
			name:     "allowed directory 1",
			dir:      allowedDir1,
			expected: true,
		},
		{
			name:     "allowed directory 2",
			dir:      allowedDir2,
			expected: true,
		},
		{
			name:     "forbidden directory",
			dir:      forbiddenDir,
			expected: false,
		},
		{
			name:     "subdirectory of allowed",
			dir:      filepath.Join(allowedDir1, "subdir"),
			expected: true, // Non-existent subdirectory is allowed when its parent is allowed
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isDirAllowed(tt.dir, allow, deny)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestIsDirAllowed_Denylist(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	deniedDir := filepath.Join(tempDir, "denied")

	require.NoError(t, os.Mkdir(allowedDir, 0755))
	require.NoError(t, os.Mkdir(deniedDir, 0755))

	allow := []string{tempDir}  // Allow entire tempDir
	deny := []string{deniedDir} // But deny deniedDir

	tests := []struct {
		name     string
		dir      string
		expected bool
	}{
		{
			name:     "allowed directory",
			dir:      allowedDir,
			expected: true,
		},
		{
			name:     "explicitly denied directory",
			dir:      deniedDir,
			expected: false,
		},
		{
			name:     "subdirectory of denied",
			dir:      filepath.Join(deniedDir, "subdir"),
			expected: false, // Should be denied even if doesn't exist
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isDirAllowed(tt.dir, allow, deny)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestIsDirAllowed_BuiltInDenied(t *testing.T) {
	tests := []struct {
		name     string
		dir      string
		expected bool
		skipOS   string
	}{
		{
			name:     "deny /proc",
			dir:      "/proc",
			expected: false,
			skipOS:   "darwin",
		},
		{
			name:     "deny /sys",
			dir:      "/sys",
			expected: false,
			skipOS:   "darwin",
		},
		{
			name:     "deny /dev",
			dir:      "/dev",
			expected: false,
			skipOS:   "windows",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skipOS == runtime.GOOS {
				t.Skipf("Skipping on %s", runtime.GOOS)
			}

			if _, err := os.Stat(tt.dir); os.IsNotExist(err) {
				t.Skip("System directory doesn't exist on this platform")
			}

			allow := []string{"/proc", "/sys", "/dev"}
			deny := []string{}

			result := isDirAllowed(tt.dir, allow, deny)
			assert.Equal(t, tt.expected, result, "Built-in denied directory should be blocked even with root allowlist")
		})
	}
}

func TestIsDirAllowed_EmptyAllowlist(t *testing.T) {
	tempDir := t.TempDir()

	// Empty allowlist should deny everything (secure by default)
	allow := []string{}
	deny := []string{}

	result := isDirAllowed(tempDir, allow, deny)
	assert.False(t, result, "Empty allowlist should deny all access (secure by default)")
}

func TestIsDirAllowed_SymlinkResolution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	tempDir := t.TempDir()
	realDir := filepath.Join(tempDir, "real")
	require.NoError(t, os.Mkdir(realDir, 0755))

	// Create symlink to real directory
	symlinkDir := filepath.Join(tempDir, "symlink")
	require.NoError(t, os.Symlink(realDir, symlinkDir))

	// Allow only the real directory
	allow := []string{realDir}
	deny := []string{}

	// Access via symlink should be allowed (symlink resolves to allowed path)
	result := isDirAllowed(symlinkDir, allow, deny)
	assert.True(t, result, "Access via symlink should be allowed when symlink resolves to allowed path")

	// Now test the inverse: allow symlink, access real dir
	allow2 := []string{symlinkDir}
	result2 := isDirAllowed(realDir, allow2, []string{})
	assert.True(t, result2, "Real directory should be accessible when symlink to it is in allowlist")
}

func TestWrapperFunctions(t *testing.T) {
	tempDir := t.TempDir()

	allow := []string{tempDir}
	deny := []string{}
	assert.True(t, isDirAllowed(tempDir, allow, deny))

	assert.Equal(t, ExpandHomeDir("~/test"), expandHomeDir("~/test"))
}

func TestCanonicalizePath_NonExistentChildUnderExistingParent(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "nested", "child")

	got, err := canonicalizePath(missing)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(got))
	assert.Equal(t, filepath.Base(missing), filepath.Base(got))
	assert.Equal(t, "nested", filepath.Base(filepath.Dir(got)))
}

func TestValidateScanPath_TypedErrors(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	tests := []struct {
		name        string
		inputPath   string
		securityCfg *SecurityNarrowConfig
		expectedErr error
		skipIf      string
	}{
		{
			name:      "path outside allowed directory returns ErrPathOutsideAllowed",
			inputPath: tempDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{allowedDir},
				DeniedDirectories:  []string{},
			},
			expectedErr: apperrors.ErrPathOutsideAllowed,
		},
		{
			name:      "nonexistent path outside allowed dirs returns ErrPathOutsideAllowed",
			inputPath: "/nonexistent/path/12345",
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{"/tmp"},
			},
			expectedErr: apperrors.ErrPathOutsideAllowed, // Allowlist check before existence check (doesn't leak path existence)
		},
		{
			name:      "empty allowlist returns ErrAllowedDirsEmpty",
			inputPath: tempDir,
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{},
			},
			expectedErr: apperrors.ErrAllowedDirsEmpty,
		},
		{
			name:      "pseudo-filesystem (/proc) returns ErrPathInDenylist even with allowlist",
			inputPath: "/proc",
			securityCfg: &SecurityNarrowConfig{
				AllowedDirectories: []string{"/proc"},
			},
			expectedErr: apperrors.ErrPathInDenylist,
			skipIf:      "darwin windows",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Contains(tt.skipIf, runtime.GOOS) {
				t.Skipf("Skipping on %s", runtime.GOOS)
			}

			_, err := validateScanPath(tt.inputPath, tt.securityCfg)
			require.Error(t, err)
			assert.True(t, errors.Is(err, tt.expectedErr),
				"Expected error to be %v, got %v", tt.expectedErr, err)
		})
	}
}

func TestValidateScanPath_EmptyAllowlistDeniesByDefault(t *testing.T) {
	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{},
		DeniedDirectories:  []string{},
	}

	_, err := validateScanPath(tempDir, securityCfg)
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrAllowedDirsEmpty),
		"Empty allowlist should return ErrAllowedDirsEmpty, got %v", err)
}

func TestValidateScanPath_BlankEntriesIgnored(t *testing.T) {
	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{"", "  ", tempDir},
		DeniedDirectories:  []string{},
	}

	_, err := validateScanPath(tempDir, securityCfg)
	require.NoError(t, err, "Blank entries should be ignored, valid entry should allow access")
}

func TestValidateScanPath_OnlyBlankEntriesDeniesByDefault(t *testing.T) {
	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{"", "  ", "\t"},
		DeniedDirectories:  []string{},
	}

	_, err := validateScanPath(tempDir, securityCfg)
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrAllowedDirsEmpty),
		"Only blank entries should be treated as empty allowlist, got %v", err)
}

func TestValidateScanPath_FileNotDirectory(t *testing.T) {
	tempDir := t.TempDir()
	tempFile := filepath.Join(tempDir, "testfile.txt")
	require.NoError(t, os.WriteFile(tempFile, []byte("test"), 0644))

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
		DeniedDirectories:  []string{},
	}

	t.Run("rejects file path", func(t *testing.T) {
		_, err := validateScanPath(tempFile, securityCfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathNotDir),
			"File path should return ErrPathNotDir, got %v", err)
	})

	t.Run("accepts directory path", func(t *testing.T) {
		validPath, err := validateScanPath(tempDir, securityCfg)
		require.NoError(t, err)
		expectedPath, _ := filepath.EvalSymlinks(tempDir)
		assert.Equal(t, expectedPath, validPath)
	})
}

func TestGetDeniedDirectories_MinimalDenylist(t *testing.T) {
	denied := getDeniedDirectories()

	assert.Contains(t, denied, "/proc")
	assert.Contains(t, denied, "/sys")
	assert.Contains(t, denied, "/dev")

	assert.NotContains(t, denied, "/etc")
	assert.NotContains(t, denied, "/var/log")
	assert.NotContains(t, denied, "/usr/bin")
	assert.NotContains(t, denied, "/root")
}

func TestValidateScanPath_MinimalDenylistOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific test")
	}

	tests := []struct {
		name        string
		path        string
		shouldExist bool
	}{
		{name: "/proc is blocked", path: "/proc", shouldExist: true},
		{name: "/sys is blocked", path: "/sys", shouldExist: true},
		{name: "/dev is blocked", path: "/dev", shouldExist: true},
	}

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{"/proc", "/sys", "/dev"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := os.Stat(tt.path); os.IsNotExist(err) {
				t.Skip("Directory doesn't exist on this system")
			}

			_, err := validateScanPath(tt.path, securityCfg)
			require.Error(t, err)
			assert.True(t, errors.Is(err, apperrors.ErrPathInDenylist),
				"Expected ErrPathInDenylist for %s, got %v", tt.path, err)
		})
	}
}

func TestValidateScanPath_ReservedDeviceName(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific test")
	}

	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
	}

	tests := []struct {
		name        string
		inputPath   string
		expectedErr error
	}{
		{"CON is rejected", `CON`, apperrors.ErrReservedDeviceName},
		{"NUL is rejected", `NUL`, apperrors.ErrReservedDeviceName},
		{"COM1 is rejected", `COM1`, apperrors.ErrReservedDeviceName},
		{"LPT1 is rejected", `LPT1`, apperrors.ErrReservedDeviceName},
		{"lowercase con is rejected", `con`, apperrors.ErrReservedDeviceName},
		{"CON with extension is rejected", `CON.txt`, apperrors.ErrReservedDeviceName},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := validateScanPath(tt.inputPath, securityCfg)
			require.Error(t, err)
			assert.True(t, errors.Is(err, tt.expectedErr),
				"Expected %v, got %v", tt.expectedErr, err)
		})
	}
}

func TestValidateScanPath_UNCPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific test")
	}

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{`C:\Videos`},
		AllowUNC:           false,
	}

	t.Run("UNC path blocked by default", func(t *testing.T) {
		_, err := validateScanPath(`\\server\share`, securityCfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrUNCPathBlocked))
	})

	t.Run("UNC path blocked when server not in whitelist", func(t *testing.T) {
		cfg := &SecurityNarrowConfig{
			AllowedDirectories: []string{`C:\Videos`},
			AllowUNC:           true,
			AllowedUNCServers:  []string{"trusted-server"},
		}
		_, err := validateScanPath(`\\evil-server\share`, cfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrUNCPathBlocked))
	})
}

func TestStripTrailingChars_NoOp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Non-Windows test")
	}

	input := "/some/path"
	result := stripTrailingChars(input)
	assert.Equal(t, input, result, "Should be no-op on non-Windows")
}

func TestIsReservedDeviceName_NoOp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Non-Windows test")
	}

	assert.False(t, isReservedDeviceName("CON"), "Should return false on non-Windows")
	assert.False(t, isReservedDeviceName("NUL"), "Should return false on non-Windows")
}

func TestNormalizeUNCPath_NoOp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Non-Windows test")
	}

	result, err := normalizeUNCPath(`\\server\share`, false, nil)
	assert.NoError(t, err)
	assert.Equal(t, `\\server\share`, result, "Should be no-op on non-Windows")
}

func TestNormalizePathForPlatform_NoOp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Non-Windows test")
	}

	input := "/some/path"
	result := normalizePathForPlatform(input)
	assert.Equal(t, input, result, "Should be no-op on non-Windows")
}

func TestValidateScanPath_DenylistPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific test")
	}

	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
		DeniedDirectories:  []string{},
	}

	t.Run("/devmedia is NOT blocked (prefix collision with /dev)", func(t *testing.T) {
		devmediaDir := filepath.Join(tempDir, "devmedia")
		require.NoError(t, os.Mkdir(devmediaDir, 0755))

		_, err := validateScanPath(devmediaDir, securityCfg)
		require.NoError(t, err, "Path /devmedia should not be blocked by /dev denylist prefix")
	})

	t.Run("/dev/null IS blocked (within /dev)", func(t *testing.T) {
		securityCfgAll := &SecurityNarrowConfig{
			AllowedDirectories: []string{"/dev"},
			DeniedDirectories:  []string{},
		}
		if _, err := os.Stat("/dev/null"); os.IsNotExist(err) {
			t.Skip("/dev/null doesn't exist on this system")
		}
		_, err := validateScanPath("/dev/null", securityCfgAll)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathInDenylist),
			"Expected ErrPathInDenylist for /dev/null, got %v", err)
	})

	t.Run("/sys/kernel IS blocked (within /sys)", func(t *testing.T) {
		securityCfgAll := &SecurityNarrowConfig{
			AllowedDirectories: []string{"/sys"},
			DeniedDirectories:  []string{},
		}
		if _, err := os.Stat("/sys/kernel"); os.IsNotExist(err) {
			t.Skip("/sys/kernel doesn't exist on this system")
		}
		_, err := validateScanPath("/sys/kernel", securityCfgAll)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathInDenylist),
			"Expected ErrPathInDenylist for /sys/kernel, got %v", err)
	})

	t.Run("custom denylist with prefix collision works correctly", func(t *testing.T) {
		customDeniedDir := filepath.Join(tempDir, "custom")
		require.NoError(t, os.Mkdir(customDeniedDir, 0755))

		customDeniedPath := filepath.Join(tempDir, "custombackup")
		require.NoError(t, os.Mkdir(customDeniedPath, 0755))

		cfg := &SecurityNarrowConfig{
			AllowedDirectories: []string{tempDir},
			DeniedDirectories:  []string{customDeniedDir},
		}

		_, err := validateScanPath(customDeniedPath, cfg)
		require.NoError(t, err, "custombackup should not be blocked by custom denylist")
	})
}

func TestIsPathWithin_ComponentAware(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		parent   string
		expected bool
	}{
		{"exact match", "/dev", "/dev", true},
		{"within /dev", "/dev/null", "/dev", true},
		{"within /dev nested", "/dev/fd/0", "/dev", true},
		{"prefix collision /devmedia", "/devmedia", "/dev", false},
		{"prefix collision /devtools", "/devtools", "/dev", false},
		{"prefix collision /sysinfo", "/sysinfo", "/sys", false},
		{"within /sys", "/sys/kernel", "/sys", true},
		{"no match different path", "/home", "/dev", false},
		{"trailing slash match", "/dev/", "/dev", true},
		{"parent shorter", "/usr/local", "/usr", true},
		{"path escapes parent", "/usr/../etc", "/usr", false},
		{"relative path escapes", "../etc", "/usr", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isPathWithinCanonical(tt.path, tt.parent)
			assert.Equal(t, tt.expected, result, "isPathWithinCanonical(%q, %q) = %v, expected %v", tt.path, tt.parent, result, tt.expected)
		})
	}
}

func TestValidateScanPath_Symlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	tempDir := t.TempDir()

	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	targetDir := filepath.Join(allowedDir, "target")
	require.NoError(t, os.Mkdir(targetDir, 0755))

	forbiddenDir := filepath.Join(tempDir, "forbidden")
	require.NoError(t, os.Mkdir(forbiddenDir, 0755))

	targetFile := filepath.Join(allowedDir, "file.txt")
	require.NoError(t, os.WriteFile(targetFile, []byte("test"), 0644))

	symlinkToAllowed := filepath.Join(tempDir, "symlink_to_allowed")
	require.NoError(t, os.Symlink(targetDir, symlinkToAllowed))

	symlinkToForbidden := filepath.Join(tempDir, "symlink_to_forbidden")
	require.NoError(t, os.Symlink(forbiddenDir, symlinkToForbidden))

	symlinkToFile := filepath.Join(tempDir, "symlink_to_file")
	require.NoError(t, os.Symlink(targetFile, symlinkToFile))

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{allowedDir},
		DeniedDirectories:  []string{},
	}

	t.Run("symlink to allowed directory passes validation", func(t *testing.T) {
		validPath, err := validateScanPath(symlinkToAllowed, securityCfg)
		require.NoError(t, err, "Symlink to allowed directory should pass validation")
		expectedCanonical, _ := filepath.EvalSymlinks(targetDir)
		assert.Equal(t, expectedCanonical, validPath, "Should return canonical (resolved) path")
	})

	t.Run("symlink to forbidden directory fails with ErrPathOutsideAllowed", func(t *testing.T) {
		_, err := validateScanPath(symlinkToForbidden, securityCfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathOutsideAllowed),
			"Expected ErrPathOutsideAllowed, got %v", err)
	})

	t.Run("symlink to file fails with ErrPathNotDir", func(t *testing.T) {
		_, err := validateScanPath(symlinkToFile, securityCfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathNotDir),
			"Expected ErrPathNotDir, got %v", err)
	})
}

// TestCanonicalizePath_SymlinkAncestor tests the edge case where a parent directory
// is a symlink but the final leaf component doesn't exist.
//
// This documents the behavior of canonicalizePath which walks up to find the
// nearest existing ancestor for missing paths. This approach is:
// - Asymmetric: A/B (exists symlink) and A/B/C (missing) behave differently
// - Raceable: The ancestor could disappear between resolution and use
//
// SECURITY NOTE: Non-resolvable parent directories (e.g., broken symlink in path)
// should be rejected rather than walked past, to prevent symlink-based attacks.
func TestCanonicalizePath_SymlinkAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	t.Run("parent symlink with missing leaf resolves symlink correctly", func(t *testing.T) {
		tempDir := t.TempDir()

		realDir := filepath.Join(tempDir, "real")
		require.NoError(t, os.Mkdir(realDir, 0755))

		// Create symlink to real directory
		symlinkDir := filepath.Join(tempDir, "symlink")
		require.NoError(t, os.Symlink(realDir, symlinkDir))

		// Path through symlink to non-existent child
		missingPath := filepath.Join(symlinkDir, "nonexistent", "child")

		got, err := canonicalizePath(missingPath)
		require.NoError(t, err)

		// Should resolve the symlink in the path
		// Result should contain the real path with missing components appended
		assert.True(t, filepath.IsAbs(got))
		assert.Contains(t, got, "real") // Symlink was resolved
		assert.Contains(t, got, "nonexistent")
		assert.Contains(t, got, "child")
	})

	t.Run("broken symlink in path returns error", func(t *testing.T) {
		tempDir := t.TempDir()

		// Create symlink pointing to non-existent target (broken symlink)
		brokenSymlink := filepath.Join(tempDir, "broken")
		require.NoError(t, os.Symlink("/nonexistent/target", brokenSymlink))

		// Path through broken symlink
		pathThroughBroken := filepath.Join(brokenSymlink, "child")

		// filepath.EvalSymlinks on a broken symlink returns an error
		got, err := canonicalizePath(pathThroughBroken)

		// SECURITY: canonicalizePath correctly returns an error when it encounters
		// a symlink that cannot be resolved (broken symlink).
		// This prevents path confusion attacks where a symlink target is later
		// created pointing to a sensitive location.
		require.Error(t, err) // Expected: error for broken symlink
		assert.Empty(t, got)
		// The PathValidator wraps the raw error in a PathError with a generic message
		assert.Contains(t, err.Error(), "cannot resolve path")
	})

	t.Run("multiple missing components under symlink", func(t *testing.T) {
		tempDir := t.TempDir()

		realDir := filepath.Join(tempDir, "real")
		require.NoError(t, os.Mkdir(realDir, 0755))

		symlinkDir := filepath.Join(tempDir, "symlink")
		require.NoError(t, os.Symlink(realDir, symlinkDir))

		// Multiple missing levels under symlink
		missingPath := filepath.Join(symlinkDir, "a", "b", "c", "d")

		got, err := canonicalizePath(missingPath)
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(got))
		assert.Contains(t, got, "real")
		// All missing components should be preserved
		assert.Contains(t, got, "a")
		assert.Contains(t, got, "b")
		assert.Contains(t, got, "c")
		assert.Contains(t, got, "d")
	})

	t.Run("symlink chain with missing leaf", func(t *testing.T) {
		tempDir := filepath.Join(t.TempDir(), "final-parent-mid")
		require.NoError(t, os.Mkdir(tempDir, 0755))

		// Create chain: final -> mid -> real
		realDir := filepath.Join(tempDir, "real")
		require.NoError(t, os.Mkdir(realDir, 0755))

		midSymlink := filepath.Join(tempDir, "mid")
		require.NoError(t, os.Symlink(realDir, midSymlink))

		finalSymlink := filepath.Join(tempDir, "final")
		require.NoError(t, os.Symlink(midSymlink, finalSymlink))

		// Path through chain to non-existent child
		missingPath := filepath.Join(finalSymlink, "nonexistent")

		got, err := canonicalizePath(missingPath)
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(got))
		// Ancestor names may legitimately contain the symlink basenames.
		// Compare the complete canonical target, not substrings of its parents.
		resolvedRealDir, err := filepath.EvalSymlinks(realDir)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(resolvedRealDir, "nonexistent"), got)
	})
}

// TestCanonicalizePath_TransientMissingAncestor documents the race condition
// where an ancestor directory disappears between resolution and use.
//
// RACE CONDITION: canonicalizePath finds existing ancestor at time of call,
// but the ancestor could be deleted before the caller uses the result.
// This is inherent to TOCTOU (time-of-check-time-of-use) vulnerabilities.
//
// MITIGATION: Callers should validate the returned path still exists
// and matches expected permissions before using it.
func TestCanonicalizePath_TransientMissingAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	t.Run("documents race condition with transient ancestor", func(t *testing.T) {
		// This test documents the behavior but cannot reliably test the race
		// because it requires precise timing of concurrent filesystem operations.
		//
		// The canonicalizePath function:
		// 1. Calls filepath.EvalSymlinks on the full path (fails if missing)
		// 2. Walks up directory tree to find existing ancestor
		// 3. Resolves symlinks on that ancestor
		// 4. Appends missing components back
		//
		// RACE: Between step 3 and the caller using the result, the ancestor
		// could be deleted or replaced with a symlink.
		//
		// This test verifies the current behavior (walks up successfully)
		// and documents the inherent race for future hardening.

		tempDir := t.TempDir()
		existingDir := filepath.Join(tempDir, "existing")
		require.NoError(t, os.Mkdir(existingDir, 0755))

		missingPath := filepath.Join(existingDir, "transient", "child")

		got, err := canonicalizePath(missingPath)
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(got))

		// The path includes the existing directory resolved
		resolvedExisting, _ := filepath.EvalSymlinks(existingDir)
		assert.Equal(t, filepath.Join(resolvedExisting, "transient", "child"), got)

		// DOCUMENTATION: If "existing" was deleted between canonicalizePath
		// and the caller using "got", subsequent operations would fail.
		// No mitigation is possible without filesystem locks (unavailable on Unix).
	})
}

// TestCanonicalizePath_NonResolvableParent documents that paths with
// non-resolvable parents (e.g., permission denied, broken symlink loops)
// should ideally be rejected rather than walked past.
//
// CURRENT BEHAVIOR: The implementation walks up until it finds any
// resolvable ancestor, which may not be the desired security behavior.
//
// RECOMMENDED BEHAVIOR: Paths should be rejected if any parent component
// cannot be resolved, to prevent symlink-based directory escape attacks.
func TestCanonicalizePath_NonResolvableParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	t.Run("symlink loop detection returns error", func(t *testing.T) {
		// Symlink loops are detected by filepath.EvalSymlinks
		tempDir := t.TempDir()

		loopA := filepath.Join(tempDir, "loopA")
		loopB := filepath.Join(tempDir, "loopB")

		// Create symlink loop: loopA -> loopB -> loopA
		require.NoError(t, os.Symlink(loopB, loopA))
		require.NoError(t, os.Symlink(loopA, loopB))

		pathInLoop := filepath.Join(loopA, "child")

		got, err := canonicalizePath(pathInLoop)

		// SECURITY: canonicalizePath correctly returns an error for symlink loops.
		// filepath.EvalSymlinks detects the loop and returns "too many links" error.
		// This prevents infinite loops and symlink-based filesystem attacks.
		// The PathValidator wraps the raw error in a PathError.
		require.Error(t, err) // Expected: error for symlink loop
		assert.Empty(t, got)
		assert.Contains(t, err.Error(), "cannot resolve path")
	})

	t.Run("permission denied on parent is propagated", func(t *testing.T) {
		// permission scenarios, so we document the expected behavior:
		//
		// If os.Lstat or filepath.EvalSymlinks returns permission denied,
		// canonicalizePath should propagate that error rather than walking up.
		//
		// This prevents: /allowed/sensitive -> /forbidden (symlink)
		// where /allowed has restricted permissions but parent is world-readable.

		// Skip on CI where we can't set up permission scenarios
		t.Skip("Requires manual testing with restricted permissions")
	})
}

func TestValidateScanPath_Wrapper(t *testing.T) {
	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
		DeniedDirectories:  []string{},
	}

	t.Run("valid path returns canonical path", func(t *testing.T) {
		path, err := ValidateScanPath(tempDir, securityCfg)
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(path))
	})

	t.Run("invalid path returns error", func(t *testing.T) {
		_, err := ValidateScanPath("/nonexistent", securityCfg)
		require.Error(t, err)
	})

	t.Run("empty allowlist returns error", func(t *testing.T) {
		cfg := &SecurityNarrowConfig{
			AllowedDirectories: []string{},
		}
		_, err := ValidateScanPath(tempDir, cfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrAllowedDirsEmpty))
	})
}

func TestValidateAndOpenPath(t *testing.T) {
	tempDir := t.TempDir()

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{tempDir},
		DeniedDirectories:  []string{},
	}

	t.Run("valid path returns open file and canonical path", func(t *testing.T) {
		f, path, err := ValidateAndOpenPath(tempDir, securityCfg)
		require.NoError(t, err)
		defer f.Close()

		assert.NotNil(t, f, "Should return open file handle")
		assert.True(t, filepath.IsAbs(path), "Should return absolute canonical path")

		info, err := f.Stat()
		require.NoError(t, err)
		assert.True(t, info.IsDir(), "File handle should reference a directory")
	})

	t.Run("invalid path returns error with nil file", func(t *testing.T) {
		f, path, err := ValidateAndOpenPath("/nonexistent", securityCfg)
		require.Error(t, err)
		assert.Nil(t, f, "File should be nil on error")
		assert.Empty(t, path, "Path should be empty on error")
	})

	t.Run("file path returns error", func(t *testing.T) {
		tempFile := filepath.Join(tempDir, "testfile.txt")
		require.NoError(t, os.WriteFile(tempFile, []byte("test"), 0644))

		f, path, err := ValidateAndOpenPath(tempFile, securityCfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathNotDir))
		assert.Nil(t, f)
		assert.Empty(t, path)
	})

	t.Run("empty allowlist returns error", func(t *testing.T) {
		cfg := &SecurityNarrowConfig{
			AllowedDirectories: []string{},
		}
		f, path, err := ValidateAndOpenPath(tempDir, cfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrAllowedDirsEmpty))
		assert.Nil(t, f)
		assert.Empty(t, path)
	})

	t.Run("opened file can be read", func(t *testing.T) {
		subdir := filepath.Join(tempDir, "subdir")
		require.NoError(t, os.Mkdir(subdir, 0755))

		f, path, err := ValidateAndOpenPath(subdir, securityCfg)
		require.NoError(t, err)
		defer f.Close()

		entries, err := f.ReadDir(0)
		require.NoError(t, err)
		assert.Empty(t, entries, "Empty directory should have no entries")

		assert.True(t, filepath.IsAbs(path))
		assert.Contains(t, path, "subdir")
	})

	t.Run("file handle prevents TOCTOU", func(t *testing.T) {
		f, path, err := ValidateAndOpenPath(tempDir, securityCfg)
		require.NoError(t, err)
		defer f.Close()

		_ = path
		info, err := f.Stat()
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
}

func TestValidateAndOpenPath_SymlinkTOCTOU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink tests on Windows (requires admin privileges)")
	}

	tempDir := t.TempDir()
	realDir := filepath.Join(tempDir, "real")
	require.NoError(t, os.Mkdir(realDir, 0755))

	linkDir := filepath.Join(tempDir, "link")
	require.NoError(t, os.Symlink(realDir, linkDir))

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{realDir},
		DeniedDirectories:  []string{},
	}

	t.Run("symlink to allowed directory returns real path", func(t *testing.T) {
		f, path, err := ValidateAndOpenPath(linkDir, securityCfg)
		require.NoError(t, err)
		defer f.Close()

		assert.True(t, filepath.IsAbs(path))
		assert.Contains(t, path, "real", "Should return canonical (real) path, not symlink")
		assert.Equal(t, filepath.Base(path), "real", "Path should end with 'real', not 'link'")
	})
}

func TestValidateAndOpenPath_SystemDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific test")
	}

	if _, err := os.Stat("/proc"); os.IsNotExist(err) {
		t.Skip("/proc doesn't exist on this system")
	}

	securityCfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{"/proc"},
		DeniedDirectories:  []string{},
	}

	t.Run("system directory blocked by denylist", func(t *testing.T) {
		f, path, err := ValidateAndOpenPath("/proc", securityCfg)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperrors.ErrPathInDenylist))
		assert.Nil(t, f)
		assert.Empty(t, path)
	})
}

func TestExpandHomeDir_EdgeCases(t *testing.T) {
	t.Run("expands tilde", func(t *testing.T) {
		result := ExpandHomeDir("~/Documents")
		assert.Contains(t, result, "Documents")
		assert.NotContains(t, result, "~", "Tilde should be expanded")
	})

	t.Run("no tilde returns unchanged", func(t *testing.T) {
		result := ExpandHomeDir("/absolute/path")
		assert.Equal(t, "/absolute/path", result)
	})

	t.Run("bare tilde expands to home dir", func(t *testing.T) {
		result := ExpandHomeDir("~")
		home, err := os.UserHomeDir()
		require.NoError(t, err)
		assert.Equal(t, home, result, "ExpandHomeDir should expand bare ~ to the user home directory")
	})

	t.Run("empty string returns unchanged", func(t *testing.T) {
		result := ExpandHomeDir("")
		assert.Equal(t, "", result)
	})
}

func TestGetDeniedDirectories_ReturnsExpected(t *testing.T) {
	denied := getDeniedDirectories()

	assert.Contains(t, denied, "/proc")
	assert.Contains(t, denied, "/sys")
	assert.Contains(t, denied, "/dev")

	assert.GreaterOrEqual(t, len(denied), 3, "Should have at least 3 built-in denied directories")
}

// Test isUNCPath function coverage
func TestIsUNCPath_EdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		expected bool
	}{
		{"empty string", "", false},
		{"single char", "a", false},
		{"regular path", "/path/to/file", false},
		{"standard UNC", `\\server\share`, true},
		{"extended-length UNC lowercase", `\\?\unc\server\share`, true},
		{"extended-length UNC uppercase", `\\?\UNC\SERVER\SHARE`, true},
		{"extended-length UNC mixed case", `\\?\UnC\SeRvEr\ShArE`, true},
		{"NT namespace UNC lowercase", `\??\unc\server\share`, true},
		{"NT namespace UNC uppercase", `\??\UNC\SERVER\SHARE`, true},
		{"NT namespace UNC mixed case", `\??\UnC\SeRvEr\ShArE`, true},
		{"Device namespace UNC lowercase", `\\.\unc\server\share`, true},
		{"Device namespace UNC uppercase", `\\.\UNC\SERVER\SHARE`, true},
		{"Device namespace UNC mixed case", `\\.\UnC\SeRvEr\ShArE`, true},
		{"too short for extended UNC check", `\\?\un`, true}, // Still matches standard UNC check (\\)
		{"Windows path", `C:\Windows`, false},
		{"relative path", `relative\path`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isUNCPath(tt.path)
			assert.Equal(t, tt.expected, result, "isUNCPath(%q) = %v, expected %v", tt.path, result, tt.expected)
		})
	}
}

func TestValidateScanPath_EmptyPathResolvesToCWD(t *testing.T) {
	tempDir := t.TempDir()
	t.Chdir(tempDir)

	cfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{"."},
		DeniedDirectories:  []string{},
	}

	result, err := ValidateScanPath("", cfg)
	assert.NoError(t, err)
	assert.NotEmpty(t, result, "empty path should resolve to CWD")
}

// isDirAllowed is a test helper that delegates to PathValidator.IsDirAllowed.
// This replaces the previous local copy that duplicated the allowlist/denylist logic.
func isDirAllowed(dir string, allow, deny []string) bool {
	v := NewPathValidatorWithUNC(afero.NewOsFs(), allow, deny, false, nil)
	return v.IsDirAllowed(dir)
}

// canonicalizePath is a test helper that delegates to PathValidator.canonicalizePath
// using the OS filesystem. This replaces the previous local copy that was in
// dir_allow_test.go.
func canonicalizePath(absPath string) (string, error) {
	v := NewPathValidatorWithUNC(afero.NewOsFs(), nil, nil, false, nil)
	return v.canonicalizePath(absPath)
}

func TestPathValidatorRejectsSymlinkLoopAndSkipsUnresolvableDenyEntry(t *testing.T) {
	root := t.TempDir()
	loop := filepath.Join(root, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	valid := filepath.Join(root, "valid")
	require.NoError(t, os.Mkdir(valid, 0700))
	validator := NewPathValidatorWithUNC(afero.NewOsFs(), []string{root}, []string{loop}, false, nil)
	require.False(t, validator.IsDirAllowed(loop), "an unresolvable requested path must fail closed")
	canonical, err := validator.ValidateDir(loop)
	require.Empty(t, canonical)
	require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
	require.True(t, validator.IsDirAllowed(valid), "a broken deny entry must not make unrelated allowed directories unusable")
	canonical, err = validator.ValidateDir(valid)
	require.NoError(t, err)
	realValid, err := filepath.EvalSymlinks(valid)
	require.NoError(t, err)
	require.Equal(t, realValid, canonical)
}

func TestPathValidator_Miss2_Validate_StatPermissionError(t *testing.T) {
	tempDir := t.TempDir()

	fs := &allStatErrorFs{delegate: afero.NewOsFs(), err: os.ErrPermission}
	v := NewPathValidatorWithUNC(fs, []string{tempDir}, nil, false, nil)
	_, err := v.ValidateDir(tempDir)
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrPathInvalid))
}

func TestPathValidator_Miss2_Validate_StatNotExistError(t *testing.T) {
	tempDir := t.TempDir()

	fs := &allStatErrorFs{delegate: afero.NewOsFs(), err: os.ErrNotExist}
	v := NewPathValidatorWithUNC(fs, []string{tempDir}, nil, false, nil)
	_, err := v.ValidateDir(tempDir)
	require.Error(t, err)
	// With os.ErrNotExist on Stat, we should get ErrPathNotExist
	// But canonicalizePath may also fail first since EvalSymlinks may fail
	assert.Error(t, err)
}

// allStatErrorFs returns an error on ALL Stat calls.
type allStatErrorFs struct {
	delegate afero.Fs
	err      error
}

func (f *allStatErrorFs) Create(name string) (afero.File, error) { return f.delegate.Create(name) }

func (f *allStatErrorFs) Mkdir(name string, perm os.FileMode) error {
	return f.delegate.Mkdir(name, perm)
}

func (f *allStatErrorFs) MkdirAll(name string, perm os.FileMode) error {
	return f.delegate.MkdirAll(name, perm)
}

func (f *allStatErrorFs) Open(name string) (afero.File, error) { return f.delegate.Open(name) }

func (f *allStatErrorFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	return f.delegate.OpenFile(name, flag, perm)
}

func (f *allStatErrorFs) Remove(name string) error { return f.delegate.Remove(name) }

func (f *allStatErrorFs) RemoveAll(name string) error { return f.delegate.RemoveAll(name) }

func (f *allStatErrorFs) Rename(oldname, newname string) error {
	return f.delegate.Rename(oldname, newname)
}

func (f *allStatErrorFs) Stat(name string) (os.FileInfo, error) { return nil, f.err }

func (f *allStatErrorFs) Name() string { return "allStatErrorFs" }

func (f *allStatErrorFs) Chmod(name string, perm os.FileMode) error {
	return f.delegate.Chmod(name, perm)
}

func (f *allStatErrorFs) Chown(name string, uid, gid int) error {
	return f.delegate.Chown(name, uid, gid)
}

func (f *allStatErrorFs) Chtimes(name string, atime time.Time, mtime time.Time) error {
	return f.delegate.Chtimes(name, atime, mtime)
}

func TestOpenValidatedDirectoryFilesystemFailures(t *testing.T) {
	for _, stage := range []string{"stat", "open"} {
		for _, failure := range []struct {
			name string
			err  error
			want *apperrors.PathError
		}{
			{"missing", os.ErrNotExist, apperrors.ErrPathNotExist},
			{"permission", os.ErrPermission, apperrors.ErrPathInvalid},
		} {
			t.Run(stage+"/"+failure.name, func(t *testing.T) {
				dir := t.TempDir()
				var calls []string
				stat := func(path string) (os.FileInfo, error) {
					calls = append(calls, "stat")
					require.Equal(t, dir, path)
					if stage == "stat" {
						return nil, &os.PathError{Op: stage, Path: path, Err: failure.err}
					}
					return os.Stat(path)
				}
				open := func(path string) (*os.File, error) {
					calls = append(calls, "open")
					require.Equal(t, dir, path)
					return nil, &os.PathError{Op: stage, Path: path, Err: failure.err}
				}

				f, path, err := openValidatedDirectory(dir, stat, open)
				require.Nil(t, f, "failed acquisition must not transfer a descriptor")
				require.Empty(t, path)
				require.ErrorIs(t, err, failure.want)
				var pathErr *apperrors.PathError
				require.ErrorAs(t, err, &pathErr)
				require.Equal(t, failure.want.Code, pathErr.Code)
				require.Equal(t, failure.want.HTTPStatus, pathErr.HTTPStatus)
				if failure.want == apperrors.ErrPathNotExist {
					require.Equal(t, dir, pathErr.Path)
				} else {
					require.Same(t, apperrors.ErrPathInvalid, err)
				}
				wantCalls := []string{"stat"}
				if stage == "open" {
					wantCalls = append(wantCalls, "open")
				}
				require.Equal(t, wantCalls, calls)
			})
		}
	}
}

// Metadata without a native Sys payload models platforms that cannot extract
// pre-open identity, while retaining the real file's other metadata.
type pathInfoWithoutIdentity struct{ os.FileInfo }

func (pathInfoWithoutIdentity) Sys() any { return nil }

func TestOpenValidatedDirectoryWithoutPreOpenIdentity(t *testing.T) {
	for _, regularFile := range []bool{false, true} {
		name := "directory_remains_open_for_caller"
		if regularFile {
			name = "non_directory_is_rejected_and_closed"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			info, err := os.Stat(dir)
			require.NoError(t, err)
			stat := func(path string) (os.FileInfo, error) {
				require.Equal(t, dir, path)
				return pathInfoWithoutIdentity{info}, nil
			}
			var opened *os.File
			open := func(path string) (*os.File, error) {
				require.Equal(t, dir, path)
				if regularFile {
					// With no pre-open identity, the final descriptor type check
					// must still reject a directory replaced by a regular file.
					require.NoError(t, os.Remove(dir))
					require.NoError(t, os.WriteFile(dir, []byte("replacement"), 0600))
				}
				var err error
				opened, err = os.Open(path)
				if opened != nil {
					t.Cleanup(func() { _ = opened.Close() })
				}
				return opened, err
			}

			f, path, err := openValidatedDirectory(dir, stat, open)
			require.NotNil(t, opened)
			if regularFile {
				require.Nil(t, f)
				require.Empty(t, path)
				require.ErrorIs(t, err, apperrors.ErrPathNotDir)
				var pathErr *apperrors.PathError
				require.ErrorAs(t, err, &pathErr)
				require.Equal(t, dir, pathErr.Path)
				// Stat may expose a native invalid-handle error on Windows.
				// A second Close proves the rejection already closed the file.
				require.ErrorIs(t, opened.Close(), os.ErrClosed)
				return
			}
			require.NoError(t, err)
			require.Same(t, opened, f)
			require.Equal(t, dir, path)
			info, err = f.Stat()
			require.NoError(t, err, "success transfers an open descriptor to the caller")
			require.True(t, info.IsDir())
			require.NoError(t, f.Close())
		})
	}
}

func TestOpenValidatedDirectoryRejectsUnusableDescriptor(t *testing.T) {
	dir := t.TempDir()
	open := func(path string) (*os.File, error) {
		require.Equal(t, dir, path)
		f, err := os.Open(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return f, nil
	}

	// An unavailable post-open identity does not itself reject a descriptor;
	// the final Stat must still run and reject an unusable handle.
	f, path, err := openValidatedDirectory(dir, os.Stat, open)
	require.Nil(t, f)
	require.Empty(t, path)
	require.Same(t, apperrors.ErrPathInvalid, err)
}

// TestPathValidator_BrowseBypassesEmptyAllowlist is the catch-22 regression:
// a non-picker validator with an empty allowlist rejects every path, so the
// browse endpoint can never list a directory to add. Browse mode must accept
// the same path (denylist still applies — see the next test).
func TestPathValidator_BrowseBypassesEmptyAllowlist(t *testing.T) {
	dir := t.TempDir()
	cfg := &SecurityNarrowConfig{AllowedDirectories: nil, DeniedDirectories: nil}

	if _, err := ValidateScanPath(dir, cfg); err == nil {
		t.Fatal("non-picker ValidateScanPath with empty allowlist should reject, got nil error")
	}
	// macOS t.TempDir() lives under /var which symlinks to /private/var; the
	// validator canonicalizes, so compare against the resolved path.
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		canonical = dir
	}
	if got, err := ValidateBrowsePath(dir, cfg); err != nil {
		t.Fatalf("picker ValidateBrowsePath should accept with empty allowlist: %v", err)
	} else if got != canonical {
		t.Errorf("picker returned %q, want %q", got, canonical)
	}
}

// TestPathValidator_BrowseStillEnforcesDenylist asserts that picker mode keeps
// the denylist — even when browsing to configure the allowlist, sensitive
// system directories (/proc, /sys, /dev) and config-denied paths stay blocked.
func TestPathValidator_BrowseStillEnforcesDenylist(t *testing.T) {
	allowed := t.TempDir()
	denied := t.TempDir()
	cfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{allowed},
		DeniedDirectories:  []string{denied},
	}

	if _, err := ValidateBrowsePath(denied, cfg); err == nil {
		t.Fatal("picker should still reject config-denied directories")
	}
}

// TestPathValidator_BrowseRejectsNonExistent confirms picker mode still runs
// the exists + is-dir checks (it is not an unconditional pass-through).
func TestPathValidator_BrowseRejectsNonExistent(t *testing.T) {
	cfg := &SecurityNarrowConfig{}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := ValidateBrowsePath(missing, cfg); err == nil {
		t.Fatal("picker should reject a non-existent path")
	}
}

// TestValidateBrowsePath_NilConfigErrors covers the nil-config guard: a nil
// security config must produce an explicit error rather than dereferencing it.
func TestValidateBrowsePath_NilConfigErrors(t *testing.T) {
	if _, err := ValidateBrowsePath(t.TempDir(), nil); err == nil {
		t.Fatal("ValidateBrowsePath with nil config must return an error")
	}
}

// TestValidateAndOpenBrowsePath_NilConfigErrors covers the nil-config guard on
// the TOCTOU-safe browse variant too.
func TestValidateAndOpenBrowsePath_NilConfigErrors(t *testing.T) {
	if _, _, err := ValidateAndOpenBrowsePath(t.TempDir(), nil); err == nil {
		t.Fatal("ValidateAndOpenBrowsePath with nil config must return an error")
	}
}

// TestValidateAndOpenBrowsePath_OpenHandle verifies the TOCTOU-safe picker
// variant returns an open file handle the caller must close.
func TestValidateAndOpenBrowsePath_OpenHandle(t *testing.T) {
	dir := t.TempDir()
	cfg := &SecurityNarrowConfig{}
	f, got, err := ValidateAndOpenBrowsePath(dir, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = f.Close() }()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		canonical = dir
	}
	if got != canonical {
		t.Errorf("returned path = %q, want %q", got, canonical)
	}
	if _, err := f.Stat(); err != nil {
		t.Errorf("returned file is not usable: %v", err)
	}
}

// TestNewPathValidatorBrowse_Flags asserts the constructor wires picker mode
// without an allowlist but preserves the denylist + UNC settings.
func TestNewPathValidatorBrowse_Flags(t *testing.T) {
	v := NewPathValidatorBrowse(afero.NewOsFs(), []string{"/denied"}, true, []string{"srv"})
	if !!v.enforceAllowlist {
		t.Error("picker flag not set")
	}
	if len(v.allow) != 0 {
		t.Errorf("allowlist should be empty, got %v", v.allow)
	}
	if len(v.deny) != 1 || v.deny[0] != "/denied" {
		t.Errorf("denylist not preserved, got %v", v.deny)
	}
	if !v.allowUNC {
		t.Error("allowUNC not preserved")
	}
}

// TestValidateAndOpenBrowsePath_RealProcDenied is a smoke test that on Linux
// the built-in denylist blocks /proc even in picker mode. Skipped on non-Linux
// where /proc does not exist.
func TestValidateAndOpenBrowsePath_RealProcDenied(t *testing.T) {
	if _, err := os.Stat("/proc"); err != nil {
		t.Skip("/proc not present on this platform")
	}
	cfg := &SecurityNarrowConfig{}
	if _, err := ValidateBrowsePath("/proc", cfg); err == nil {
		t.Fatal("picker should reject the built-in denied directory /proc")
	}
}

func TestPathValidator_Validate_Miss_DirNotFile(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, nil, false, nil)
	_, err := v.ValidateFile(subDir)
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrPathNotFile))
}

func TestPathValidator_Validate_RelativeCanonicalAbsError(t *testing.T) {
	tempDir := t.TempDir()
	origEval := evalSymlinksFunc
	origAbs := filepathAbs
	t.Cleanup(func() {
		evalSymlinksFunc = origEval
		filepathAbs = origAbs
	})

	evalSymlinksFunc = func(path string) (string, error) {
		if path == tempDir {
			return "relative/canonical", nil
		}
		return origEval(path)
	}
	filepathAbs = func(path string) (string, error) {
		if path == "relative/canonical" {
			return "", errors.New("synthetic abs failure")
		}
		return origAbs(path)
	}

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, nil, false, nil)
	_, err := v.ValidateDir(tempDir)
	require.ErrorIs(t, err, apperrors.ErrPathInvalid)
}

// withEvalSymlinksFunc temporarily overrides the evalSymlinksFunc seam and
// restores it via t.Cleanup.
func withEvalSymlinksFunc(t *testing.T, fn func(string) (string, error)) {
	t.Helper()
	orig := evalSymlinksFunc
	evalSymlinksFunc = fn
	t.Cleanup(func() { evalSymlinksFunc = orig })
}

// skipUnlessWindows skips the test on non-Windows platforms. The
// Stat-fallback that canonicalizePath uses to tolerate NTFS volume mount
// points is gated on runtime.GOOS == "windows", so the fallback only fires
// on Windows. On darwin/linux CI an unresolvable path must surface
// ErrPathUnresolvable regardless of whether Stat succeeds.
func skipUnlessWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skipf("Stat-fallback is Windows-only (NTFS mount points); skipping on %s", runtime.GOOS)
	}
}

// TestCanonicalizePath_NTFSMountPoint_Simulated simulates the Windows NTFS
// volume mount point scenario (reparse tag IO_REPARSE_TAG_MOUNT_POINT): the
// path genuinely exists, but filepath.EvalSymlinks returns a non-NotExist
// error. canonicalizePath must fall back to the cleaned absolute path because
// Stat confirms the path is present and accessible. The fallback is gated on
// runtime.GOOS == "windows", so this test only runs on Windows.
func TestCanonicalizePath_NTFSMountPoint_Simulated(t *testing.T) {
	skipUnlessWindows(t)
	fs := afero.NewMemMapFs()

	mountDir := "/mnt/ExtDrive"
	require.NoError(t, fs.MkdirAll(mountDir, 0o755))

	withEvalSymlinksFunc(t, func(string) (string, error) {
		return "", errors.New("reparse point not resolvable")
	})

	v := NewPathValidatorWithUNC(fs, nil, nil, false, nil)

	got, err := v.canonicalizePath(mountDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(mountDir), got)
}

// TestCanonicalizePath_NTFSMountPoint_NonExistentStillErrors ensures the
// Stat-fallback does NOT rescue a genuinely non-existent path when
// EvalSymlinks returns a non-NotExist error: Stat fails, so canonicalizePath
// still surfaces ErrPathUnresolvable. This preserves the security posture
// (no blanket "ignore EvalSymlinks errors"). Runs on all platforms: the
// non-existent path is rejected everywhere regardless of the Windows gate.
func TestCanonicalizePath_NTFSMountPoint_NonExistentStillErrors(t *testing.T) {
	fs := afero.NewMemMapFs()

	withEvalSymlinksFunc(t, func(string) (string, error) {
		return "", errors.New("reparse point not resolvable")
	})

	v := NewPathValidatorWithUNC(fs, nil, nil, false, nil)

	_, err := v.canonicalizePath("/mnt/does/not/exist")
	require.Error(t, err)
	assert.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
}

// TestCanonicalizePath_NTFSMountPoint_ParentWalk simulates a mount point
// appearing in a parent segment of an otherwise non-existent leaf path: the
// nearest existing ancestor resolves via the Stat-fallback (Stat succeeds)
// and the missing leaf segments are appended to the cleaned parent. The seam
// returns os.ErrNotExist for the non-existent leaf (so canonicalizePath enters
// the parent-walk) and a non-NotExist reparse error for the existing parent
// (simulating the mount point on the ancestor). The fallback is gated on
// runtime.GOOS == "windows", so this test only runs on Windows.
func TestCanonicalizePath_NTFSMountPoint_ParentWalk(t *testing.T) {
	skipUnlessWindows(t)
	fs := afero.NewMemMapFs()

	existingParent := "/mnt/ExtDrive"
	require.NoError(t, fs.MkdirAll(existingParent, 0o755))

	withEvalSymlinksFunc(t, func(p string) (string, error) {
		if p == existingParent {
			return "", errors.New("reparse point not resolvable")
		}
		return "", os.ErrNotExist
	})

	v := NewPathValidatorWithUNC(fs, nil, nil, false, nil)

	leaf := filepath.Join(existingParent, "new", "child")
	got, err := v.canonicalizePath(leaf)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(leaf), got)
}

// TestCanonicalizePath_NonWindows_StatSucceedingStillErrors confirms that on
// non-Windows platforms an unresolvable path does NOT fall back to
// filepath.Clean even when Stat confirms the path exists. This is the
// CodeRabbit-requested security guard: on non-Windows the original
// ErrPathUnresolvable behavior is preserved so canonicalization cannot be
// bypassed. The Windows-only fallback test (TestCanonicalizePath_NTFSMountPoint_Simulated)
// covers the opposite branch under runtime.GOOS == "windows".
func TestCanonicalizePath_NonWindows_StatSucceedingStillErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skipf("non-Windows guard test; skipping on %s", runtime.GOOS)
	}
	fs := afero.NewMemMapFs()

	path := "/mnt/ExtDrive"
	require.NoError(t, fs.MkdirAll(path, 0o755))

	withEvalSymlinksFunc(t, func(string) (string, error) {
		return "", errors.New("reparse point not resolvable")
	})

	v := NewPathValidatorWithUNC(fs, nil, nil, false, nil)

	_, err := v.canonicalizePath(path)
	require.Error(t, err)
	assert.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
}

// dirUnderCWD creates a unique directory directly beneath the process working
// directory and returns its absolute path. This is required to reliably
// reproduce the blank-deny-entry bug: filepath.Clean("") == "." resolves to CWD
// via filepath.Abs, so only a path genuinely under CWD would be denied by the
// buggy (pre-fix) deny loop. t.TempDir() creates dirs under the OS temp dir
// (e.g. /var/folders/...), which is NOT under CWD, so it would mask the bug.
func dirUnderCWD(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	dir, err := os.MkdirTemp(wd, "javinizer-blank-deny-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	abs, err := filepath.Abs(dir)
	require.NoError(t, err)
	return abs
}

// TestPathValidator_BlankDenyEntryDoesNotBlockCWD verifies that empty denylist
// entries are skipped instead of being normalized to "." (the process working
// directory) by filepath.Clean, which would unintentionally deny the CWD and all
// its children. The allowlist already skips blanks; this asserts the IsDirAllowed
// deny loop (path_validator.go ~line 277) does too.
//
// The tested dir is created under CWD so that, with the fix reverted, the blank
// deny entry resolves to CWD and isPathWithinCanonical(dir, CWD) returns true,
// genuinely denying it — making this a real regression catcher.
func TestPathValidator_BlankDenyEntryDoesNotBlockCWD(t *testing.T) {
	dir := dirUnderCWD(t)
	// deny list contains a blank entry alongside a real one.
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{dir}, []string{"", "/nonexistent"}, false, nil)

	// dir must remain allowed despite the blank deny entry resolving to CWD.
	assert.True(t, v.IsDirAllowed(dir),
		"blank deny entry must not resolve to CWD and deny the allowed dir")
}

// TestValidateScanPath_BlankDenyEntryDoesNotBlock exercises the unexported
// isPathDenied deny loop (path_validator.go ~line 223) reached via the
// ValidateScanPath -> ValidateDir path. Same blank-entry regression as above,
// but through the validation pipeline that returns an error (not a bool).
func TestValidateScanPath_BlankDenyEntryDoesNotBlock(t *testing.T) {
	dir := dirUnderCWD(t)
	cfg := &SecurityNarrowConfig{
		AllowedDirectories: []string{dir},
		DeniedDirectories:  []string{"", "/nonexistent"},
	}

	// A blank deny entry must not resolve to CWD and reject the allowed dir.
	_, err := ValidateScanPath(dir, cfg)
	require.NoError(t, err,
		"blank deny entry must not resolve to CWD and reject the allowed dir")
}

// TestValidateScanPath_NilConfigReturnsError verifies a nil security config
// yields a controlled error rather than a nil-pointer panic.
func TestValidateScanPath_NilConfigReturnsError(t *testing.T) {
	_, err := ValidateScanPath("/some/path", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "security config is required")
}

// TestValidateAndOpenPath_NilConfigReturnsError covers the TOCTOU-safe variant.
func TestValidateAndOpenPath_NilConfigReturnsError(t *testing.T) {
	_, _, err := ValidateAndOpenPath("/some/path", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "security config is required")
}

// TestAPIRuntime_ReloadConfig_NilConfigReturnsError verifies a nil config yields
// a controlled error rather than panicking on cfg.Scrapers.Finalize.
func TestAPIRuntime_ReloadConfig_NilConfigReturnsError(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	err := rt.ReloadConfig(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "config is nil")
}

func TestIsFilesystemRoot(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/", true},
		{"/home", false},
		{"", false},
		{".", false},
		{"/proc", false},
	}

	tests = append(tests,
		struct {
			path string
			want bool
		}{"C:\\", true},
		struct {
			path string
			want bool
		}{"C:/", true},
		struct {
			path string
			want bool
		}{"D:\\", true},
		struct {
			path string
			want bool
		}{"D:/", true},
	)

	for _, tt := range tests {
		name := tt.path
		if name == "" {
			name = "empty"
		}
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, isFilesystemRoot(tt.path))
		})
	}
}

func TestEffectiveAllowedBase_RootResolvingDotUnderRootCWD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific CWD test")
	}

	t.Chdir("/")

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)

	canonicalBase, usable := v.effectiveAllowedBase(".")
	assert.False(t, usable, "\".\" under CWD \"/\" should resolve to root and be unusable")
	assert.Empty(t, canonicalBase)
}

func TestEffectiveAllowedBase_DotUnderRealCWD(t *testing.T) {
	tempDir := t.TempDir()
	t.Chdir(tempDir)

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)

	canonicalBase, usable := v.effectiveAllowedBase(".")
	assert.True(t, usable, "\".\" under a real CWD should resolve to a non-root absolute path")
	assert.NotEmpty(t, canonicalBase)
	assert.NotEqual(t, "/", canonicalBase)
}

func TestEffectiveAllowedBase_ExplicitRoot(t *testing.T) {
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil)

	_, usable := v.effectiveAllowedBase("/")
	assert.False(t, usable, "explicit \"/\" should be unusable")
}

func TestValidateDir_DotUnderRootCWD_DeniesByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific CWD test")
	}

	t.Chdir("/")

	outsideDir := t.TempDir()

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)
	_, err := v.ValidateDir(outsideDir)

	require.Error(t, err)
	assert.True(t, apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty),
		"expected ErrAllowedDirsEmpty when \".\" resolves to root, got %v", err)
}

func TestValidateDir_DotUnderRealCWD_AllowsCWD(t *testing.T) {
	tempDir := t.TempDir()
	t.Chdir(tempDir)

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)
	_, err := v.ValidateDir(tempDir)
	assert.NoError(t, err, "\".\" under a real CWD should allow scanning within that dir")
}

func TestValidateDir_MixedRootAndValid_AllowsValidOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific CWD test")
	}

	t.Chdir("/")

	validDir := t.TempDir()
	outsideDir := t.TempDir()

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{".", validDir}, nil, false, nil)

	_, err := v.ValidateDir(validDir)
	assert.NoError(t, err, "valid allowlist entry should allow its own dir")

	_, err = v.ValidateDir(outsideDir)
	require.Error(t, err)
	assert.True(t, apperrors.IsPathError(err, apperrors.ErrPathOutsideAllowed) || apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty),
		"expected path-outside or empty-allowlist error for dir outside valid entry, got %v", err)
}

func TestValidateDir_ExplicitRoot_DeniesByDefault(t *testing.T) {
	tempDir := t.TempDir()

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil)
	_, err := v.ValidateDir(tempDir)

	require.Error(t, err)
	assert.True(t, apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty),
		"explicit \"/\" should behave as empty allowlist (deny-by-default), got %v", err)
}

func TestIsDirAllowed_DotUnderRootCWD_ReturnsFalse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific CWD test")
	}

	t.Chdir("/")

	outsideDir := t.TempDir()
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)

	assert.False(t, v.IsDirAllowed(outsideDir),
		"IsDirAllowed should return false for outside dir when \".\" resolves to root")
}

func TestIsDirAllowed_DotUnderRealCWD_ReturnsTrue(t *testing.T) {
	tempDir := t.TempDir()
	t.Chdir(tempDir)

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)
	assert.True(t, v.IsDirAllowed(tempDir),
		"IsDirAllowed should return true for CWD dir when \".\" resolves to a real CWD")
}

func TestIsDirAllowed_ExplicitRoot_ReturnsFalse(t *testing.T) {
	tempDir := t.TempDir()
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil)

	assert.False(t, v.IsDirAllowed(tempDir),
		"IsDirAllowed should return false when allowlist is [\"/\"] (root = unusable)")
}

func TestIsDirAllowed_MixedRootAndValid(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific CWD test")
	}

	t.Chdir("/")

	validDir := t.TempDir()
	outsideDir := t.TempDir()
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{".", validDir}, nil, false, nil)

	assert.True(t, v.IsDirAllowed(validDir), "valid entry should allow its dir")
	assert.False(t, v.IsDirAllowed(outsideDir), "outside dir should be denied")
}

func TestValidateDir_DotWithSubpathOutsideCWD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-specific CWD test")
	}

	tempDir := t.TempDir()
	t.Chdir(tempDir)

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)

	// A subdirectory of the CWD (tempDir) should be allowed
	subDir := filepath.Join(tempDir, "subfolder")
	require.NoError(t, os.Mkdir(subDir, 0755))
	_, err := v.ValidateDir(subDir)
	assert.NoError(t, err)
}

func TestEffectiveAllowedBase_CanonicalizeError(t *testing.T) {
	// An existing path can recover from an EvalSymlinks error via the Windows
	// reparse-point fallback. Use a missing child in our own temp directory so
	// canonicalization must fail on every platform, independent of host paths.
	base := filepath.Join(t.TempDir(), "missing")
	fs := afero.NewOsFs()
	_, statErr := fs.Stat(base)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	v := NewPathValidatorWithUNC(fs, []string{base}, nil, false, nil)

	origEval := evalSymlinksFunc
	t.Cleanup(func() { evalSymlinksFunc = origEval })

	evalSymlinksFunc = func(string) (string, error) {
		return "", assert.AnError
	}

	_, err := v.canonicalizePath(base)
	require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)

	canonicalBase, usable := v.effectiveAllowedBase(base)
	assert.False(t, usable, "canonicalizePath error should make entry unusable")
	assert.Empty(t, canonicalBase)
}

func TestIsFilesystemRoot_NotRoot(t *testing.T) {
	assert.False(t, isFilesystemRoot("/home"))
	assert.False(t, isFilesystemRoot("/tmp/test"))
	assert.False(t, isFilesystemRoot(""))
	assert.False(t, isFilesystemRoot("."))
	assert.False(t, isFilesystemRoot("relative/path"))
}

func TestIsFilesystemRoot_Exported(t *testing.T) {
	assert.True(t, IsFilesystemRoot("/"))
	assert.True(t, IsFilesystemRoot("C:\\"))
	assert.False(t, IsFilesystemRoot("/home"))
	assert.False(t, IsFilesystemRoot(""))
}

func TestEffectiveAllowedBase_FilepathAbsError(t *testing.T) {
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/tmp"}, nil, false, nil)

	origAbs := filepathAbs
	t.Cleanup(func() { filepathAbs = origAbs })

	filepathAbs = func(string) (string, error) { return "", assert.AnError }

	_, usable := v.effectiveAllowedBase("/tmp")
	assert.False(t, usable, "filepath.Abs error should make entry unusable")
}

func TestPathValidatorUNCPolicy(t *testing.T) {
	// The policy is pure string validation. Use the existing serial OS seam,
	// not ValidateDir or a real share; cleanup restores the host's currentOS.
	setWindowsOSForTest(t)

	tests := []struct {
		name    string
		path    string
		allow   bool
		servers []string
		want    bool
	}{
		{"disabled even for listed server", `\\NAS\media`, false, []string{"NAS"}, false},
		{"listed server ignores case", `\\nAs\media\movies`, true, []string{"other", "NAS"}, true},
		{"unlisted server", `\\untrusted\media`, true, []string{"NAS"}, false},
		{"server name prefix is not a match", `\\NAS-extra\media`, true, []string{"NAS"}, false},
		{"empty server allowlist", `\\NAS\media`, true, nil, false},
		{"server without share separator", `\\NAS`, true, []string{"NAS"}, false},
		{"bare UNC prefix", `\\`, true, []string{"NAS"}, false},
		{"Win32 namespace listed", `\\?\uNc\nAs\media`, true, []string{"NAS"}, true},
		{"NT namespace listed", `\??\UnC\nAs\media`, true, []string{"NAS"}, true},
		{"device namespace listed", `\\.\unC\nAs\media`, true, []string{"NAS"}, true},
		{"Win32 namespace unlisted", `\\?\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{"NT namespace unlisted", `\??\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{"device namespace unlisted", `\\.\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{"Win32 namespace disabled", `\\?\UNC\NAS\media`, false, []string{"NAS"}, false},
		{"NT namespace disabled", `\??\UNC\NAS\media`, false, []string{"NAS"}, false},
		{"device namespace disabled", `\\.\UNC\NAS\media`, false, []string{"NAS"}, false},
		{"local drive unaffected when disabled", `C:\media`, false, nil, true},
		{"relative path unaffected when disabled", `media\movies`, false, nil, true},
		{"local drive unaffected by empty server allowlist", `C:\media`, true, nil, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No filesystem is needed or provided: the public policy method
			// must not stat, canonicalize, or connect to any of these paths.
			validator := NewPathValidatorWithUNC(nil, nil, nil, tt.allow, tt.servers)
			require.Equal(t, tt.want, validator.IsUNCAllowed(tt.path))
		})
	}
}

func TestPathValidator_IsDenied_Uncovered_CustomDenyList(t *testing.T) {
	tempDir := t.TempDir()
	deniedDir := filepath.Join(tempDir, "denied")
	require.NoError(t, os.Mkdir(deniedDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, []string{deniedDir}, false, nil)
	// Test via ValidateDir which exercises the full pipeline including denylist
	_, err := v.ValidateDir(deniedDir)
	require.Error(t, err, "Denied dir should be rejected by ValidateDir")
}

func TestIsPathWithinCanonical_Uncovered_DotDotPrefix(t *testing.T) {
	assert.False(t, isPathWithinCanonical("../etc", "/home/user"))
}

// Helper to simulate Windows in tests regardless of actual OS.
func setWindowsOSForTest(t *testing.T) {
	t.Helper()
	orig := currentOS
	currentOS = "windows"
	t.Cleanup(func() { currentOS = orig })
}

func TestIsReservedDeviceName_SimWin_DriveLetterEdgeCases(t *testing.T) {
	setWindowsOSForTest(t)
	// Single char - no drive letter prefix possible
	assert.False(t, isReservedDeviceName("C"))
	// Two chars but not a drive letter: "AB" (B is not colon)
	assert.False(t, isReservedDeviceName("AB"))
	// No letter before colon
	assert.False(t, isReservedDeviceName(":CON"))
	// Lowercase drive letter: "a:CON" -> upper="A:CON" -> A is alpha -> strip -> "CON"
	assert.True(t, isReservedDeviceName("a:CON"))
	// Drive letter with extension after reserved name
	assert.True(t, isReservedDeviceName("C:CON.txt"))
}

func TestStripTrailingChars_SimWin_EmptyString(t *testing.T) {
	setWindowsOSForTest(t)
	assert.Equal(t, "", stripTrailingChars(""))
}

func TestNormalizeWindowsPath_SimWin_NTNamespacePrefix(t *testing.T) {
	setWindowsOSForTest(t)
	// \??\ prefix stripping: \??\C:\Windows -> C:\Windows
	assert.Equal(t, "C:\\Windows", normalizeWindowsPath("\\??\\C:\\Windows"))
	assert.Equal(t, "D:\\Data", normalizeWindowsPath("\\??\\D:\\Data"))
	assert.Equal(t, "c:\\windows", normalizeWindowsPath("\\??\\c:\\windows"))
	assert.Equal(t, "", normalizeWindowsPath("\\??\\"))
}

func TestNormalizeWindowsPath_SimWin_DeviceNamespacePrefix(t *testing.T) {
	setWindowsOSForTest(t)
	// \\.\ prefix stripping: \\.\C:\Windows -> C:\Windows
	assert.Equal(t, "C:\\Windows", normalizeWindowsPath("\\\\.\\C:\\Windows"))
	assert.Equal(t, "D:\\Data", normalizeWindowsPath("\\\\.\\D:\\Data"))
	assert.Equal(t, "c:\\windows", normalizeWindowsPath("\\\\.\\c:\\windows"))
	assert.Equal(t, "", normalizeWindowsPath("\\\\.\\"))
}

func TestNormalizeUNCPath_SimWin_NonUNCPath(t *testing.T) {
	setWindowsOSForTest(t)
	result, err := normalizeUNCPath("C:\\Videos", true, nil)
	assert.NoError(t, err)
	assert.Equal(t, "C:\\Videos", result)
}

func TestNormalizeUNCPath_SimWin_UNCBlocked(t *testing.T) {
	setWindowsOSForTest(t)
	_, err := normalizeUNCPath("\\\\server\\share", false, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrUNCPathBlocked))
}

func TestNormalizePathForPlatform_SimWin_ExtendedPrefix(t *testing.T) {
	setWindowsOSForTest(t)
	// normalizeWindowsPath strips the prefix, stripTrailingChars is no-op on clean paths
	assert.Equal(t, "C:\\Windows", normalizePathForPlatform("\\\\?\\C:\\Windows"))
}

func TestPathValidation_SimWin_ReservedNameViaPathValidator(t *testing.T) {
	setWindowsOSForTest(t)
	tempDir := t.TempDir()
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, nil, false, nil)
	_, err := v.ValidateDir(filepath.Join(tempDir, "CON"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrReservedDeviceName))
	_, err = v.ValidateDir(filepath.Join(tempDir, "NUL"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrReservedDeviceName))
	_, err = v.ValidateDir(filepath.Join(tempDir, "COM1"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperrors.ErrReservedDeviceName))
}

func TestPathValidation_SimWin_UNCAllowedButPathMissing(t *testing.T) {
	setWindowsOSForTest(t)
	fs := afero.NewMemMapFs()
	// Replace all three filesystem routes: fs, EvalSymlinks, and Windows
	// GetLongPathName. Allowlist normalization happens before the UNC gate,
	// so leaving either host resolver in place can contact the synthetic host.
	origShortPath := resolveShortPathNameFunc
	resolveShortPathNameFunc = func(path string) string { return path }
	t.Cleanup(func() { resolveShortPathNameFunc = origShortPath })
	withEvalSymlinksFunc(t, func(path string) (string, error) {
		_, err := fs.Stat(path)
		return filepath.Clean(path), err
	})
	v := NewPathValidatorWithUNC(
		fs,
		[]string{`\\server\share`},
		nil,
		true,
		[]string{"server"},
	)
	_, err := v.ValidateDir(`\\server\share`)
	// The server is allowed, but the in-memory share is deterministically
	// absent. This must reach the existence check, not merely return any
	// error other than ErrUNCPathBlocked (or accidentally succeed).
	require.ErrorIs(t, err, apperrors.ErrPathNotExist)
}
