package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	FormatVersion = 2
	titleMaxRunes = 80
)

var errDamagedRoots = NewError(ErrCorrupt, "The folders this session works in were not saved correctly.")

var (
	idPattern  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,62}[A-Za-z0-9_-])?$`)
	deviceName = regexp.MustCompile(`^(?i)(?:con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\..*)?$`)
	wsRunRe    = regexp.MustCompile(`\s+`)
)

// SessionMeta holds cached summary metadata about a saved session.
type SessionMeta struct {
	ID            string              `json:"id"`
	CreatedAt     int64               `json:"createdAt"`
	UpdatedAt     int64               `json:"updatedAt"`
	Cwd           string              `json:"cwd"`
	WorkspaceMode types.WorkspaceMode `json:"workspaceMode,omitempty"`
	// Roots are the folders of a session that works in several, the first of which is Cwd. With one it is empty.
	Roots        []types.WorkspaceRoot `json:"roots,omitempty"`
	ForkedFrom   *types.ForkOrigin     `json:"forkedFrom,omitempty"`
	Title        string                `json:"title"`
	Provider     string                `json:"provider"`
	Model        string                `json:"model"`
	MessageCount int                   `json:"messageCount"`
}

// Workspace is the folders the session works in, however many they are.
func (m SessionMeta) Workspace() []types.WorkspaceRoot {
	if len(m.Roots) > 0 {
		return m.Roots
	}
	return types.SingleRoot(m.Cwd)
}

// IsValidID validates a session or artifact identifier for safe cross-platform file names.
func IsValidID(id string) bool {
	return idPattern.MatchString(id) && !deviceName.MatchString(id)
}

// AssertValidID returns ErrInvalidID if id is unsafe as a filename.
func AssertValidID(id string) error {
	if !IsValidID(id) {
		return NewError(ErrInvalidID, "Invalid session id.")
	}
	return nil
}

// NewSessionID generates a sortable UTC timestamp + random hex session ID.
func NewSessionID(now ...time.Time) string {
	t := time.Now().UTC()
	if len(now) > 0 {
		t = now[0].UTC()
	}
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("%s-%s", t.Format("20060102-150405"), hex.EncodeToString(rnd[:]))
}

// HeaderRecord is line 1 of a <id>.jsonl file.
type HeaderRecord struct {
	Type          string                `json:"type"`
	V             int                   `json:"v"`
	ID            string                `json:"id"`
	CreatedAt     int64                 `json:"createdAt"`
	Cwd           string                `json:"cwd"`
	WorkspaceMode types.WorkspaceMode   `json:"workspaceMode,omitempty"`
	Roots         []types.WorkspaceRoot `json:"roots,omitempty"`
	ForkedFrom    *types.ForkOrigin     `json:"forkedFrom,omitempty"`
}

// WorkspaceRecord appends a dynamic workspace attachment or upgrade to <id>.jsonl.
type WorkspaceRecord struct {
	Type          string                `json:"type"`
	At            int64                 `json:"at"`
	Cwd           string                `json:"cwd"`
	WorkspaceMode types.WorkspaceMode   `json:"workspaceMode"`
	Roots         []types.WorkspaceRoot `json:"roots,omitempty"`
}

// MessageRecord appends one message node to <id>.jsonl.
type MessageRecord struct {
	Type     string        `json:"type"`
	At       int64         `json:"at"`
	ID       string        `json:"id,omitempty"`
	ParentID *string       `json:"parentId"`
	Message  types.Message `json:"message"`
}

// KeptNode is one preserved post-compaction message inside CompactionRecord.
type KeptNode struct {
	ID      string        `json:"id"`
	At      int64         `json:"at"`
	Message types.Message `json:"message"`
	// OriginID is the node this one was copied from. Optional: records written before it existed lack it.
	OriginID string `json:"originId,omitempty"`
}

// CompactionRecord appends a compaction summary root plus kept trailing messages.
type CompactionRecord struct {
	Type     string        `json:"type"`
	At       int64         `json:"at"`
	ID       string        `json:"id"`
	ParentID *string       `json:"parentId"`
	Summary  string        `json:"summary"`
	Message  types.Message `json:"message"`
	Kept     []KeptNode    `json:"kept"`
}

// ClearRecord records a /clear branch reset.
type ClearRecord struct {
	Type     string  `json:"type"`
	At       int64   `json:"at"`
	ID       string  `json:"id"`
	ParentID *string `json:"parentId"`
}

// BranchRecord switches the active branch head pointer.
type BranchRecord struct {
	Type     string  `json:"type"`
	At       int64   `json:"at"`
	TargetID *string `json:"targetId"`
}

// TitleRecord appends an explicit user-assigned session title to <id>.jsonl.
type TitleRecord struct {
	Type  string `json:"type"`
	At    int64  `json:"at"`
	Title string `json:"title"`
}

// EncodeRecord serializes a record as a single LF-terminated JSON line without HTML escaping.
func EncodeRecord(record any) ([]byte, error) {
	raw, err := fsutil.MarshalJSONNoEscape(record)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// decodeRequired decodes the JSON object data into v and reports whether it could and every key was there
// with a value. A struct alone cannot tell a missing field from a zero one.
func decodeRequired(data []byte, v any, keys ...string) bool {
	var present map[string]json.RawMessage
	if json.Unmarshal(data, &present) != nil {
		return false
	}
	for _, key := range keys {
		if raw, ok := present[key]; !ok || string(raw) == "null" {
			return false
		}
	}
	return json.Unmarshal(data, v) == nil
}

// storedWorkspaceMode keeps a saved mode that fits cwd, and otherwise derives the mode from cwd.
func storedWorkspaceMode(mode types.WorkspaceMode, cwd string) types.WorkspaceMode {
	resolved, err := types.ResolveWorkspaceMode(mode, cwd)
	if err != nil {
		resolved, _ = types.ResolveWorkspaceMode("", cwd)
	}
	return resolved
}

// validForkOrigin reports whether a session's fork lineage is absent or complete.
func validForkOrigin(f *types.ForkOrigin) bool {
	return f == nil || strings.TrimSpace(f.SessionID) != "" && f.At != 0
}

// validRoots reports whether the folders saved with a session are absent or usable. Usable ones are several, begin with
// cwd and can be told apart by name. Whoever finds others must not go on with cwd alone: the paths in the history start
// with the names of the folders.
func validRoots(roots []types.WorkspaceRoot, cwd string) bool {
	return roots == nil || len(roots) > 1 && roots[0].Path == cwd && types.CheckRoots(roots) == nil
}

// DamagedWorkspace stands for a workspace record whose folders cannot be used. It is not skipped like other unusable
// records, because the session would then go on in the folders it had before.
type DamagedWorkspace struct{}

// ParseHeader validates line 1 of a session JSONL file.
func ParseHeader(line, expectedID string) (HeaderRecord, error) {
	// A newer format may change any other field, so the version is judged before the rest is read.
	var version struct {
		Type string `json:"type"`
		V    *int   `json:"v"`
	}
	if json.Unmarshal([]byte(line), &version) != nil || version.Type != "session" || version.V == nil {
		return HeaderRecord{}, NewError(ErrCorrupt, "The session file does not start with a valid header.")
	}
	if *version.V > FormatVersion {
		return HeaderRecord{}, NewError(ErrUnsupported, "This session was saved by a newer version of Albiagent.")
	}
	if *version.V < FormatVersion {
		return HeaderRecord{}, NewError(ErrUnsupported, "This session was saved by an older version of Albiagent and is no longer supported.")
	}
	var h HeaderRecord
	if !decodeRequired([]byte(line), &h, "id", "createdAt", "cwd") || h.ID != expectedID {
		return HeaderRecord{}, NewError(ErrCorrupt, "The session file does not match its name.")
	}
	if !validForkOrigin(h.ForkedFrom) {
		return HeaderRecord{}, NewError(ErrCorrupt, "The session header has invalid fork metadata.")
	}
	if !validRoots(h.Roots, h.Cwd) {
		return HeaderRecord{}, errDamagedRoots
	}
	h.WorkspaceMode = storedWorkspaceMode(h.WorkspaceMode, h.Cwd)
	return h, nil
}

// wireRecord is the union of the fields of every record type. Decoding into it keeps tool inputs and native
// payloads as the bytes on disk, so a resumed session replays exactly what the live one sent.
type wireRecord struct {
	Type          string                `json:"type"`
	At            int64                 `json:"at"`
	ID            string                `json:"id"`
	ParentID      *string               `json:"parentId"`
	TargetID      *string               `json:"targetId"`
	Message       types.Message         `json:"message"`
	Summary       string                `json:"summary"`
	Kept          []KeptNode            `json:"kept"`
	Cwd           string                `json:"cwd"`
	WorkspaceMode string                `json:"workspaceMode"`
	Roots         []types.WorkspaceRoot `json:"roots"`
	Title         string                `json:"title"`
}

// sanitizeMessage drops the blocks of m that a fork or a compaction could not write back, and reports whether
// m belongs in the history: it needs a role. A record whose message it rejects is skipped and counted in
// LoadedSession.Skipped.
func sanitizeMessage(m *types.Message) bool {
	if m.Role != "user" && m.Role != "assistant" {
		return false
	}
	m.Content = slices.DeleteFunc(m.Content, func(p types.ContentPart) bool { return !p.Known() })
	for i := range m.Content {
		m.Content[i].Parts = slices.DeleteFunc(m.Content[i].Parts, func(p types.ToolResultPart) bool { return !p.Known() })
	}
	return true
}

// ParseRecord decodes one non-header record line; ok=false for lines that are truncated, mistyped or unusable.
func ParseRecord(line []byte) (any, bool) {
	rec, ok := parseRecord(line)
	if !ok {
		var probe struct {
			Type  string          `json:"type"`
			Roots json.RawMessage `json:"roots"`
		}
		if json.Unmarshal(line, &probe) == nil && probe.Type == "workspace" && probe.Roots != nil {
			return DamagedWorkspace{}, true
		}
	}
	return rec, ok
}

func parseRecord(line []byte) (any, bool) {
	var w wireRecord
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, false
	}
	switch w.Type {
	case "message":
		if w.ID == "" || !sanitizeMessage(&w.Message) {
			return nil, false
		}
		return MessageRecord{Type: w.Type, At: w.At, ID: w.ID, ParentID: w.ParentID, Message: w.Message}, true

	case "compaction":
		if w.ID == "" || !sanitizeMessage(&w.Message) {
			return nil, false
		}
		for i := range w.Kept {
			if w.Kept[i].ID == "" || !sanitizeMessage(&w.Kept[i].Message) {
				return nil, false
			}
		}
		return CompactionRecord{Type: w.Type, At: w.At, ID: w.ID, ParentID: w.ParentID, Summary: w.Summary, Message: w.Message, Kept: w.Kept}, true

	case "clear":
		return ClearRecord{Type: w.Type, At: w.At, ID: w.ID, ParentID: w.ParentID}, true

	case "branch":
		return BranchRecord{Type: w.Type, At: w.At, TargetID: w.TargetID}, true

	case "workspace":
		mode, valid := types.ParseWorkspaceMode(w.WorkspaceMode)
		if !valid {
			return nil, false
		}
		if _, err := types.ResolveWorkspaceMode(mode, w.Cwd); err != nil || !validRoots(w.Roots, w.Cwd) {
			return nil, false
		}
		return WorkspaceRecord{Type: w.Type, At: w.At, Cwd: w.Cwd, WorkspaceMode: mode, Roots: w.Roots}, true

	case "title":
		title := NormalizeTitle(w.Title)
		if title == "" {
			return nil, false
		}
		return TitleRecord{Type: w.Type, At: w.At, Title: title}, true

	default:
		return nil, false
	}
}

// ParseMeta validates a cached <id>.json metadata file.
func ParseMeta(data []byte, id string) (SessionMeta, bool) {
	var m SessionMeta
	if !decodeRequired(data, &m, "id", "createdAt", "updatedAt", "cwd", "title", "provider", "model", "messageCount") ||
		m.ID != id || !validForkOrigin(m.ForkedFrom) || !validRoots(m.Roots, m.Cwd) {
		return SessionMeta{}, false
	}
	m.WorkspaceMode = storedWorkspaceMode(m.WorkspaceMode, m.Cwd)
	return m, true
}

// NormalizeTitle trims and collapses whitespace into a single line bounded to titleMaxRunes.
func NormalizeTitle(raw string) string {
	squeezed := strings.TrimSpace(wsRunRe.ReplaceAllString(raw, " "))
	runes := []rune(squeezed)
	if len(runes) > titleMaxRunes {
		return string(runes[:titleMaxRunes-1]) + "…"
	}
	return squeezed
}

// TitleFromMessage derives a short single-line title from the first non-empty line of a user message.
func TitleFromMessage(msg types.Message) string {
	if msg.Role != "user" || msg.Kind == "compaction" || msg.Kind == "notice" {
		return ""
	}
	var textParts []string
	for _, p := range msg.Content {
		if p.Type == "text" {
			textParts = append(textParts, p.Text)
		}
	}
	joined := strings.Join(textParts, "\n")
	var firstLine string
	for line := range strings.SplitSeq(joined, "\n") {
		if strings.TrimSpace(line) != "" {
			firstLine = line
			break
		}
	}
	return NormalizeTitle(firstLine)
}
