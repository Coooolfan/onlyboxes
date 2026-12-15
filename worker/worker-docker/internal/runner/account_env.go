package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	terminalSessionScopePrefix    = "obx"
	terminalSessionScopeSeparator = ":"
	accountEnvFileSuffix          = ".env"
	accountEnvFailedMessage       = "account environment could not be loaded"
)

var (
	accountEnvIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	accountEnvLinePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

func validateAccountEnvDir(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}

// accountEnvFile returns the env file for the account that owns a session, or
// an empty path when there is none. Console scopes every session ID as
// obx:<account_id>:<session_id> using the authenticated account, so only the
// first two segments identify the owner.
func accountEnvFile(dir string, sessionID string) (string, error) {
	if dir == "" {
		return "", nil
	}
	parts := strings.SplitN(sessionID, terminalSessionScopeSeparator, 3)
	if len(parts) != 3 || parts[0] != terminalSessionScopePrefix || !accountEnvIDPattern.MatchString(parts[1]) {
		return "", nil
	}

	path := filepath.Join(dir, parts[1]+accountEnvFileSuffix)
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := validateAccountEnv(string(content)); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return path, nil
}

// validateAccountEnv accepts blank lines, comments and NAME=VALUE. Docker
// would echo a malformed line in its error and resolve a bare NAME from the
// worker's own environment, so both are rejected here by line number only.
func validateAccountEnv(content string) error {
	for index, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if utf8.ValidString(line) &&
			(trimmed == "" || trimmed[0] == '#' || accountEnvLinePattern.MatchString(trimmed)) {
			continue
		}
		return fmt.Errorf("line %d must be NAME=VALUE in UTF-8", index+1)
	}
	return nil
}
