package panel

import (
	"context"
	"testing"
	"time"

	"sova/internal/agent"
)

func TestPHPChoice(t *testing.T) {
	s := &Server{}
	set := func(info agent.StackInfo) { s.stackInfo, s.stackAt = info, time.Now() }
	ctx := context.Background()
	check := func(want, v string, install bool) {
		t.Helper()
		if gv, gi := s.phpChoice(ctx, want); gv != v || gi != install {
			t.Errorf("phpChoice(%s) = %s %v, want %s %v", want, gv, gi, v, install)
		}
	}
	// A fresh Ubuntu: only its own PHP, the extra repository not on yet.
	set(agent.StackInfo{Distro: "ubuntu", DefaultPHP: "8.3", PHP: []agent.PHPVersion{{Version: "8.3", Installed: true, Default: true}}})
	check("5.4", "7.4", true) // never PHP 5: 7.4 with the compatibility layer, from the extra repository
	check("7.4", "7.4", true)
	check("8.3", "8.3", false)
	// The repository on: PHP 5 is offered there, but not taken.
	set(agent.StackInfo{Distro: "ubuntu", ExtraRepo: true, DefaultPHP: "8.3", PHP: []agent.PHPVersion{
		{Version: "8.3", Installed: true}, {Version: "7.4"}, {Version: "5.6", Installed: true}}})
	check("5.6", "7.4", true)
	check("7.1", "7.4", true)
	check("8.1", "8.3", false) // not in any repository: the nearest newer
	// Elsewhere, without the repository: the nearest newer one.
	set(agent.StackInfo{Distro: "almalinux", DefaultPHP: "8.3", PHP: []agent.PHPVersion{{Version: "8.3", Installed: true}}})
	check("7.4", "8.3", false)
}
