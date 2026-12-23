package store

import (
	"time"

	"github.com/amustafa/stackr/internal/graph"
)

// Backend defines the interface for stackr metadata storage.
type Backend interface {
	Init() error
	Exists() bool
	Root() string

	ReadGraph() (*graph.Graph, error)
	WriteGraph(g *graph.Graph) error

	ReadConfig() (*Config, error)
	WriteConfig(cfg *Config) error

	ReadPRInfo() (*PRInfo, error)
	WritePRInfo(info *PRInfo) error
	UpdatePRInfo(apply func(*PRInfo) bool) error

	ReadRebaseState() (*RebaseState, error)
	WriteRebaseState(rs *RebaseState) error
	ClearRebaseState() error
	HasRebaseState() bool

	ReadGetState() (*GetState, error)
	WriteGetState(gs *GetState) error
	ClearGetState() error
	HasGetState() bool

	SaveSnapshot(operation, branch string) error
	PopSnapshot() (*UndoEvent, []byte, error)

	// Push Records are Local Data by design — see ADR-0014. They must never be
	// written into the shared metadata at refs/stackr/data.
	PushRecordFor(remote, branch string) string
	PushRecordTimeFor(remote, branch string) time.Time
	SetPushRecord(remote, branch, sha string) error
	DeletePushRecordsForBranch(branch string) error
}
