package supervisor

import (
	"context"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// codeMapper is the index of the workspace's code: Deps.CodeMap, unless
// code_map.adapter is none (the default), when there is no index and the
// kluzo_code_* tools are not listed (ADR 0021).
func (s *Supervisor) codeMapper() ports.CodeMapper {
	if a := s.cfg.Project.Config.CodeMap.Adapter; a == "" || a == "none" {
		return nil
	}
	return s.d.CodeMap
}

// indexCode brings the index of the workspace to tip, the commit of the
// milestone branch, unless it is already there. The index is optional context:
// a failure is logged, the tools answer `unavailable` and the sessions go on
// with the tools of the harness.
func (s *Supervisor) indexCode(ctx context.Context, tip string) {
	m := s.codeMapper()
	if m == nil {
		return
	}
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	if s.indexed == tip {
		return
	}
	if err := m.Update(ctx, tip); err != nil {
		s.d.Log.Warn("code index not updated", "workspace", s.cfg.Workspace, "tip", tip, "err", err)
		return
	}
	s.indexed = tip
}

// indexMilestoneTip indexes the tip of the milestone branch as it is now.
func (s *Supervisor) indexMilestoneTip(ctx context.Context) {
	if s.codeMapper() == nil {
		return
	}
	tip, err := s.d.Git.Head(ctx, s.cfg.Repo, s.cfg.Branch)
	if err != nil {
		s.d.Log.Warn("code index not built: milestone tip unknown", "workspace", s.cfg.Workspace, "err", err)
		return
	}
	s.indexCode(ctx, tip)
}
