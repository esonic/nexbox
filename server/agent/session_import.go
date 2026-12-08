package agent

import (
	"errors"
	"time"

	"github.com/esonic/nexbox/store"
)

// ErrImportNotFound is returned when the requested native session no longer
// exists (or does not belong to the given working directory).
var ErrImportNotFound = errors.New("native session not found")

// ImportableSession is a native agent session discovered on disk. It is the
// cheap listing form: nothing beyond the first prompt is parsed.
type ImportableSession struct {
	ID        string    `json:"agent_session_id"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
	Size      int64     `json:"size"`
}

// ListOptions selects a page of importable sessions.
type ListOptions struct {
	// Before, when non-zero, keeps only sessions last modified strictly before
	// it (the UpdatedAt of the previous page's last item).
	Before time.Time
	// Limit is the page size; 0 means unlimited.
	Limit int
	// Skip drops sessions NexBox already has, before they are opened.
	Skip func(id string) bool
}

// ImportedMessage is one NexBox chat message reconstructed from a native log.
type ImportedMessage struct {
	Role      string
	Parts     []store.MessagePart
	Metadata  store.MessageMetadata
	CreatedAt time.Time
}

// ImportedSession is a native session converted to NexBox's message shape.
type ImportedSession struct {
	Title    string
	Model    string
	Messages []ImportedMessage
}

// SessionImporter reads an agent CLI's own on-disk session store.
type SessionImporter interface {
	// ListSessions returns one page of the native sessions recorded for
	// workDir, newest first. Only the page (plus one probe) is opened, so cost
	// does not grow with the size of the CLI's history.
	ListSessions(workDir string, opts ListOptions) (page []ImportableSession, hasMore bool, err error)
	// LoadSession parses one native session into NexBox messages.
	LoadSession(workDir, id string) (*ImportedSession, error)
}
