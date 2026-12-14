package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sova/internal/agent"
)

// moduleCmd: the server owner's own modules, from a folder on this server.
func moduleCmd(ctx context.Context, args []string) error {
	if len(args) != 2 || args[0] != "install" && args[0] != "remove" {
		return errors.New("usage: sova module install FOLDER | sova module remove NAME")
	}
	if os.Geteuid() != 0 {
		return errors.New("sova module must run as root")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if args[0] == "remove" {
		if err := agent.RemoveLocalModule(ctx, args[1]); err != nil {
			return err
		}
		fmt.Println("Removed. Its settings stay in /var/lib/private/sova-module-" + args[1])
		return nil
	}
	dir, err := filepath.Abs(args[1])
	if err != nil {
		return err
	}
	m, err := agent.InstallLocalModule(ctx, dir)
	if err != nil {
		return err
	}
	c := &agent.Client{Socket: config().AgentSocket}
	if err := c.CallTimeout(ctx, time.Minute, "module.own", map[string]string{"name": m.Name}, nil); err != nil {
		fmt.Fprintln(os.Stderr, "note: the watch of new files may report this module:", err)
	}
	fmt.Printf("%s %s is installed. Reload the panel's page: it is in the menu.\n", m.Name, m.Version)
	if m.User != "" {
		fmt.Println("It runs as", m.User)
	}
	if len(m.Access) > 0 {
		fmt.Println("Access:", strings.Join(m.Access, ", "))
	}
	return nil
}
