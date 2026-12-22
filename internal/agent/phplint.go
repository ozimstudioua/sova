package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"

	"sova/internal/fsop"
)

type PHPLintParams struct {
	Owner   string
	PHP     string
	Content string
}

// handlePHPLint checks the syntax of a text with the site's PHP. Nothing in
// it is run: php -l only compiles, as the site's owner and without php.ini.
func handlePHPLint(ctx context.Context, raw json.RawMessage) (any, error) {
	var p PHPLintParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !phpVerRe.MatchString(p.PHP) || len(p.Content) > fsop.MaxEdit {
		return nil, errors.New("invalid PHP version or text")
	}
	su, err := lookupOwner(p.Owner)
	if err != nil {
		return nil, err
	}
	out, err := asUserFor(ctx, 20*time.Second, su, []byte(p.Content), "/usr/bin/php"+p.PHP, "-n", "-d", "display_errors=stdout", "-d", "log_errors=0", "-l")
	if err == nil {
		return map[string]string{"error": ""}, nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 255 {
		return nil, err // PHP did not say: not installed, killed
	}
	return map[string]string{"error": lintMessage(string(out))}, nil
}

func lintMessage(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "Errors parsing") {
			l = strings.NewReplacer(" in Standard input code", "", " in -", "").Replace(l)
			if r := []rune(l); len(r) > 300 {
				l = string(r[:300]) + "…"
			}
			return l
		}
	}
	return "PHP syntax error"
}
