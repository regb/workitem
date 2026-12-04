package app_test

import (
	"context"
	"io"
	"strings"

	"github.com/regb/workitem/internal/app"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/repofiles"
)

// Unit tests with fake Git do not have real repositories. Translate the small
// set of commands those tests fake at the execution boundary. Integration tests
// still run the commands in real host slots unless they inject an adapter fault.
type fixtureSlots struct{ app *app.App }

func (p fixtureSlots) Slot(ctx context.Context, m model.Manifest) (workspacecore.Slot, error) {
	slot, err := workspacecore.NewSlots(p.app.Git, p.app.ResolveItem).WithSnapshotGit(gitpkg.New("git")).WithRepositoryFiles(repofiles.CopyInto).Slot(ctx, m)
	if err != nil {
		return nil, err
	}
	return &fixtureSlot{Slot: slot, app: p.app}, nil
}

type fixtureSlot struct {
	workspacecore.Slot
	app      *app.App
	commit   string
	excluded []string
}

func (s *fixtureSlot) Exec(ctx context.Context, req workspacecore.ExecRequest) (int, error) {
	args := req.Argv
	if len(args) < 2 || args[0] != "git" {
		return s.Slot.Exec(ctx, req)
	}
	command := strings.Join(args[1:], " ")
	var run func() error
	switch command {
	case "ls-files --others --exclude-standard -z":
		run = func() error {
			paths, err := s.app.Git.UntrackedFiles(ctx, s.HostPath())
			if err == nil && req.Stdout != nil {
				for _, p := range paths {
					_, err = io.WriteString(req.Stdout, p+"\x00")
					if err != nil {
						break
					}
				}
			}
			return err
		}
	case "status --porcelain":
		run = func() error {
			out, err := s.app.Git.StatusPorcelain(ctx, s.HostPath())
			if err == nil && req.Stdout != nil {
				_, err = io.WriteString(req.Stdout, out)
			}
			return err
		}
	case "update-index -q --refresh":
		if g, ok := s.app.Git.(interface {
			UpdateIndexRefresh(context.Context, string) error
		}); ok {
			run = func() error { return g.UpdateIndexRefresh(ctx, s.HostPath()) }
		}
	default:
		if len(args) == 8 && strings.Join(args[1:6], " ") == "-c submodule.recurse=false read-tree -m -u" {
			if g, ok := s.app.Git.(interface {
				ReadTreeMergeUpdate(context.Context, string, string, string) error
			}); ok {
				run = func() error { return g.ReadTreeMergeUpdate(ctx, s.HostPath(), args[6], args[7]) }
			}
		}
	}
	if g, fake := s.app.Git.(*fakeGit); fake && run == nil {
		write := func(value string) error {
			if req.Stdout == nil {
				return nil
			}
			_, err := io.WriteString(req.Stdout, value)
			return err
		}
		switch {
		case strings.HasPrefix(command, "rev-parse --git-path "):
			run = func() error { return write(".git/" + args[3] + "\n") }
		case strings.HasPrefix(command, "add --all -- ."):
			run = func() error {
				s.excluded = nil
				for _, arg := range args[5:] {
					s.excluded = append(s.excluded, strings.TrimPrefix(arg, ":(exclude,literal)"))
				}
				return nil
			}
		case strings.HasPrefix(command, "-c commit.gpgsign=false commit --no-verify --quiet -m "):
			run = func() error {
				var err error
				s.commit, err = g.CommitAllExcept(ctx, s.HostPath(), args[7], s.excluded)
				return err
			}
		case command == "rev-parse --verify HEAD^{commit}":
			run = func() error {
				if s.commit != "" {
					return write(s.commit + "\n")
				}
				head, err := g.Head(ctx, s.HostPath())
				if err != nil {
					return err
				}
				return write(head + "\n")
			}
		}
	}
	if run == nil {
		return s.Slot.Exec(ctx, req)
	}
	// Even injected commands must check the captured claim before acting.
	if code, err := s.Slot.Exec(ctx, workspacecore.ExecRequest{Argv: []string{"true"}}); err != nil || code != 0 {
		return code, err
	}
	return 0, run()
}
