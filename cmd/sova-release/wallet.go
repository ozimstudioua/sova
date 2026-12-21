package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The passphrase may live in KDE's wallet: encrypted on the disk, open while
// the maintainer is signed in. It goes there only after it has opened the key,
// and through pipes, never in a command line or a file.
const walletEntry = "sova-release"

// askWallet and tellWallet are replaced in tests.
var (
	askWallet = func() string {
		out, err := walletRun("", "-r")
		if err != nil {
			return ""
		}
		return strings.TrimSuffix(out, "\n")
	}
	tellWallet = func(pass string) error {
		if _, err := walletRun(pass, "-w"); err != nil {
			return err
		}
		if askWallet() != pass {
			return errors.New("the wallet did not keep it")
		}
		return nil
	}
)

func walletRun(in, action string) (string, error) {
	// Another key, as in the tests of the scripts, has another passphrase.
	if os.Getenv("SOVA_RELEASE_KEY") != "" {
		return "", errors.New("the wallet is for the usual key only")
	}
	// Two minutes: a closed wallet asks for its own password in a window.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kwallet-query", action, walletEntry, "kdewallet")
	cmd.Stdin = strings.NewReader(in)
	out, err := cmd.Output()
	return string(out), err
}
