package livewire

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// ReadSecretFile reads a single printable credential from a private file.
func ReadSecretFile(path, env, credential string) (string, error) {
	return ReadSecretFileLimit(path, env, credential, 4096)
}

// ReadSecretFileLimit reads a private credential with the given file size limit.
func ReadSecretFileLimit(path, env, credential string, maxSecretBytes int64) (string, error) {
	if info, err := os.Stat(path); err != nil || info.Mode() != 0o600 {
		return "", fmt.Errorf("%s must be a regular file with mode 0600", env)
	}
	file, err := os.Open(path) //nolint:gosec // Operator-selected credential file.
	if err != nil {
		return "", fmt.Errorf("cannot open %s", env)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || info.Mode() != 0o600 {
		return "", fmt.Errorf("%s must be a regular file with mode 0600", env)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxSecretBytes+1))
	secret := strings.TrimSpace(string(raw))
	if err != nil || int64(len(raw)) > maxSecretBytes || secret == "" || strings.ContainsFunc(secret, func(c rune) bool { return c <= ' ' || c > '~' }) {
		return "", fmt.Errorf("%s must contain one %s", env, credential)
	}
	return secret, nil
}
