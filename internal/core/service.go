package core

import (
	"context"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

// Service implements Engine by composing Backend with the core context, history, diff, and restore engines.
type Service struct {
	Backend backend.Backend
}

// Compile-time assertion that *Service satisfies Engine.
var _ Engine = (*Service)(nil)

// NewService constructs a core Service backed by b.
func NewService(b backend.Backend) *Service {
	return &Service{Backend: b}
}

func (s *Service) ResolveContext(path string) (TargetContext, error) {
	return ResolveContext(s.Backend, path)
}

func (s *Service) ListFilteredSnapshots(ctx context.Context, tc TargetContext) ([]SnapRef, error) {
	return ListFilteredSnapshots(ctx, s.Backend, tc)
}

func (s *Service) FileHistory(ctx context.Context, tc TargetContext, relPath string, includeUnchanged bool) ([]FileVersion, error) {
	return FileHistory(ctx, s.Backend, tc, relPath, includeUnchanged)
}

func (s *Service) DiffDirectory(ctx context.Context, tc TargetContext, fromSnap, toSnap string) ([]backend.DiffEntry, bool, error) {
	return DiffDirectory(ctx, s.Backend, tc, fromSnap, toSnap)
}

func (s *Service) RenderFileDiff(ctx context.Context, snapPath, livePath string, mode DiffMode, renderer string) (FileDiffResult, error) {
	return RenderFileDiff(ctx, snapPath, livePath, mode, renderer)
}

func (s *Service) CreateSnapshot(dataset, snapName string) error {
	return s.Backend.CreateSnapshot(dataset, snapName)
}

func (s *Service) DestroySnapshot(dataset, snapName string) error {
	return s.Backend.DestroySnapshot(dataset, snapName)
}

func (s *Service) DryRunRestore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	return DryRunRestore(ctx, opts)
}

func (s *Service) ExecuteRestore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	return ExecuteRestore(ctx, s.Backend, opts)
}

func (s *Service) BuildRestoreCommand(opts RestoreOptions) []string {
	return BuildRestoreCommand(opts)
}
