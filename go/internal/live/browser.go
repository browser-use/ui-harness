package live

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func openInBrowser(ctx context.Context, command []string, target string) error {
	if len(command) == 0 {
		return errors.New("no dedicated browser configured")
	}
	if target == "" || strings.ContainsRune(target, 0) {
		return errors.New("open_in_browser requires a path or URL")
	}
	if strings.Contains(target, "://") && !filepath.IsAbs(target) && !strings.HasPrefix(target, "~/") {
		u, err := url.Parse(target)
		if err != nil || !((u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" ||
			u.Scheme == "file" && (u.Host == "" || u.Host == "localhost") && filepath.IsAbs(u.Path)) {
			return errors.New("open_in_browser requires a local file path or an HTTP(S) URL")
		}
		target = u.String()
	} else {
		if path, ok := strings.CutPrefix(target, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return errors.New("cannot resolve the home directory")
			}
			target = filepath.Join(home, path)
		}
		path, err := filepath.Abs(target)
		if err != nil {
			return errors.New("cannot resolve the browser file path")
		}
		target = (&url.URL{Scheme: "file", Path: path}).String()
	}
	args := append([]string(nil), command[1:]...)
	args = append(args, target)
	if err := exec.CommandContext(ctx, command[0], args...).Run(); err != nil { //nolint:gosec // Operator-configured command with a single URL argument.
		return errors.New("could not open the target in dedicated Chrome")
	}
	return nil
}
