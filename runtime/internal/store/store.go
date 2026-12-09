package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// LoadedSession contains reconstructed messages, full history tree, and metadata for one session.
type LoadedSession struct {
	Meta     SessionMeta
	Messages []types.Message
	Tree     *types.SessionTreeState
	Skipped  int
}

// ListFilter filters sessions returned by SessionStore.List.
type ListFilter struct {
	Cwd string
}

// SessionStore persists conversations on disk as append-only <id>.jsonl files with <id>.json caches.
type SessionStore struct {
	Dir string
}

// NewSessionStore creates a SessionStore rooted at dir.
func NewSessionStore(dir string) *SessionStore {
	return &SessionStore{Dir: dir}
}

func (s *SessionStore) file(id, ext string) (string, error) {
	if err := AssertValidID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, id+"."+ext), nil
}

// Record creates a lazy Recording for a new session (writes nothing until the first message).
func (s *SessionStore) Record(providerID, model, cwd string, opts RecordingOptions) *Recording {
	now := time.Now().UnixMilli()
	absCwd, wsMode := resolveAbsCwdAndMode(cwd, opts.WorkspaceMode)
	sessID := NewSessionID()
	if strings.TrimSpace(opts.ID) != "" && IsValidID(opts.ID) {
		sessID = opts.ID
	}
	meta := SessionMeta{
		ID:            sessID,
		CreatedAt:     now,
		UpdatedAt:     now,
		Cwd:           absCwd,
		WorkspaceMode: wsMode,
		ForkedFrom:    cloneForkOrigin(opts.ForkedFrom),
		Provider:      providerID,
		Model:         model,
	}
	return newRecording(s.Dir, meta, false, 0, opts)
}

func resolveAbsCwdAndMode(cwd string, requested types.WorkspaceMode) (string, types.WorkspaceMode) {
	absCwd := ""
	if strings.TrimSpace(cwd) != "" {
		var err error
		absCwd, err = filepath.Abs(cwd)
		if err != nil {
			absCwd = filepath.Clean(cwd)
		}
	}
	wsMode, err := types.ResolveWorkspaceMode(requested, absCwd)
	if err != nil {
		if absCwd == "" {
			wsMode = types.WorkspaceModeNone
		} else {
			wsMode = types.WorkspaceModeCoding
		}
	}
	return absCwd, wsMode
}

func cloneForkOrigin(in *types.ForkOrigin) *types.ForkOrigin {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

// CreateFork materializes an independent forked session on disk with its prefix tree and
// returns an active Recording ready for additional events.
func (s *SessionStore) CreateFork(
	providerID string,
	model string,
	cwd string,
	tree types.SessionTreeState,
	forkedFrom types.ForkOrigin,
	opts RecordingOptions,
) (*Recording, error) {
	absCwd, wsMode := resolveAbsCwdAndMode(cwd, opts.WorkspaceMode)
	if strings.TrimSpace(forkedFrom.SessionID) == "" {
		return nil, NewError(ErrInvalidID, "Fork origin session id is required.")
	}

	now := time.Now().UnixMilli()
	if forkedFrom.At == 0 {
		forkedFrom.At = now
	}
	origin := cloneForkOrigin(&forkedFrom)
	newID := NewSessionID()
	if strings.TrimSpace(opts.ID) != "" {
		if err := AssertValidID(opts.ID); err != nil {
			return nil, err
		}
		newID = opts.ID
	}

	var buf bytes.Buffer
	headerLine, err := EncodeRecord(HeaderRecord{
		Type:          "session",
		V:             FormatVersion,
		ID:            newID,
		CreatedAt:     now,
		Cwd:           absCwd,
		WorkspaceMode: wsMode,
		ForkedFrom:    origin,
	})
	if err != nil {
		return nil, err
	}
	buf.Write(headerLine)

	nodeMap := make(map[string]*types.HistoryNode, len(tree.Nodes))
	for i := range tree.Nodes {
		n := tree.Nodes[i]
		cp := n
		nodeMap[cp.ID] = &cp

		var rec any
		if cp.ResetBranch && cp.Message.Kind == "compaction" {
			rec = CompactionRecord{
				Type:     "compaction",
				At:       cp.At,
				ID:       cp.ID,
				ParentID: cp.ParentID,
				Summary:  "",
				Message:  cp.Message,
				Kept:     []KeptNode{},
			}
		} else {
			rec = MessageRecord{
				Type:     "message",
				At:       cp.At,
				ID:       cp.ID,
				ParentID: cp.ParentID,
				Message:  cp.Message,
			}
		}
		line, err := EncodeRecord(rec)
		if err != nil {
			return nil, err
		}
		buf.Write(line)
	}

	_, activeMsgs := types.ReconstructBranchHistory(nodeMap, tree.HeadID)
	title := ""
	for _, m := range activeMsgs {
		if m.Kind != "insert" {
			if t := TitleFromMessage(m); t != "" {
				title = t
				break
			}
		}
	}
	if title == "" {
		for _, m := range activeMsgs {
			if t := TitleFromMessage(m); t != "" {
				title = t
				break
			}
		}
	}

	jsonlPath, err := s.file(newID, "jsonl")
	if err != nil {
		return nil, err
	}
	if err := fsutil.WriteFileAtomic(jsonlPath, buf.Bytes()); err != nil {
		return nil, err
	}

	meta := SessionMeta{
		ID:            newID,
		CreatedAt:     now,
		UpdatedAt:     now,
		Cwd:           absCwd,
		WorkspaceMode: wsMode,
		ForkedFrom:    origin,
		Title:         title,
		Provider:      providerID,
		Model:         model,
		MessageCount:  len(activeMsgs),
	}
	opts.WorkspaceMode = wsMode
	opts.ForkedFrom = origin
	rec := newRecording(s.Dir, meta, true, len(activeMsgs), opts)
	if err := rec.writeMeta(meta); err != nil {
		rec.Stop()
		_ = os.Remove(jsonlPath)
		return nil, err
	}
	return rec, nil
}

// Resume creates a Recording that appends new events to an already-saved session file.
func (s *SessionStore) Resume(providerID, model string, meta SessionMeta, activeCount int, opts RecordingOptions) (*Recording, error) {
	if err := AssertValidID(meta.ID); err != nil {
		return nil, err
	}
	if providerID != "" {
		meta.Provider = providerID
	}
	if model != "" {
		meta.Model = model
	}
	return newRecording(s.Dir, meta, true, activeCount, opts), nil
}

// Load reads and reconstructs a saved session by id.
func (s *SessionStore) Load(id string) (LoadedSession, error) {
	jsonlFile, err := s.file(id, "jsonl")
	if err != nil {
		return LoadedSession{}, err
	}
	rawBytes, err := os.ReadFile(jsonlFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LoadedSession{}, NewError(ErrNotFound, "No session with that id.")
		}
		return LoadedSession{}, NewError(ErrCorrupt, "The session file could not be read.")
	}

	lines := strings.Split(string(rawBytes), "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	headerLine := ""
	if i < len(lines) {
		headerLine = lines[i]
		i++
	}
	header, err := ParseHeader(headerLine, id)
	if err != nil {
		return LoadedSession{}, err
	}

	nodes := make(map[string]*types.HistoryNode)
	nodeOrder := make([]string, 0)
	var allMessages []types.Message
	var headID *string
	seq := 0
	skipped := 0
	lastAt := header.CreatedAt
	cwd := header.Cwd
	wsMode := header.WorkspaceMode
	explicitTitle := ""
	hasExplicitTitle := false

	addNode := func(n *types.HistoryNode) {
		if _, exists := nodes[n.ID]; !exists {
			nodeOrder = append(nodeOrder, n.ID)
		}
		nodes[n.ID] = n
	}

	for _, line := range lines[i:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		recAny, ok := ParseRecord(line)
		if !ok {
			skipped++
			continue
		}
		switch rec := recAny.(type) {
		case MessageRecord:
			lastAt = rec.At
			nodeID := rec.ID
			if nodeID == "" {
				nodeID = rec.Message.ID
			}
			if nodeID == "" {
				seq++
				nodeID = fmt.Sprintf("v1_%d", seq)
			}
			var parentID *string
			if rec.HasParentID {
				if rec.ParentID == nil {
					parentID = nil
				} else if _, exists := nodes[*rec.ParentID]; exists {
					p := *rec.ParentID
					parentID = &p
				} else if headID != nil {
					p := *headID
					parentID = &p
				}
			} else if headID != nil {
				p := *headID
				parentID = &p
			}
			addNode(&types.HistoryNode{
				ID:          nodeID,
				ParentID:    parentID,
				At:          rec.At,
				Message:     rec.Message,
				ResetBranch: rec.Message.Kind == "compaction",
			})
			h := nodeID
			headID = &h
			allMessages = append(allMessages, rec.Message)

		case CompactionRecord:
			lastAt = rec.At
			var parentID *string
			if rec.ParentID != nil {
				if _, exists := nodes[*rec.ParentID]; exists {
					p := *rec.ParentID
					parentID = &p
				} else if headID != nil {
					p := *headID
					parentID = &p
				}
			}
			addNode(&types.HistoryNode{
				ID:          rec.ID,
				ParentID:    parentID,
				At:          rec.At,
				Message:     rec.Message,
				ResetBranch: true,
			})
			prev := rec.ID
			for _, k := range rec.Kept {
				p := prev
				addNode(&types.HistoryNode{
					ID:       k.ID,
					ParentID: &p,
					At:       k.At,
					Message:  k.Message,
				})
				prev = k.ID
			}
			h := prev
			headID = &h
			allMessages = append(allMessages, rec.Message)

		case ClearRecord:
			lastAt = rec.At
			headID = nil

		case BranchRecord:
			lastAt = rec.At
			if rec.TargetID == nil {
				headID = nil
			} else if _, exists := nodes[*rec.TargetID]; exists {
				t := *rec.TargetID
				headID = &t
			}

		case WorkspaceRecord:
			lastAt = rec.At
			cwd = rec.Cwd
			wsMode = rec.WorkspaceMode

		case TitleRecord:
			explicitTitle = rec.Title
			hasExplicitTitle = true
		}
	}

	_, activeMessages := types.ReconstructBranchHistory(nodes, headID)
	treeNodes := make([]types.HistoryNode, 0, len(nodeOrder))
	for _, nid := range nodeOrder {
		if n, ok := nodes[nid]; ok {
			treeNodes = append(treeNodes, *n)
		}
	}
	var headCopy *string
	if headID != nil {
		h := *headID
		headCopy = &h
	}
	tree := &types.SessionTreeState{HeadID: headCopy, Nodes: treeNodes}

	cached, hasCached := s.readMeta(id)
	var lastAssistant *types.Message
	for j := len(activeMessages) - 1; j >= 0; j-- {
		if activeMessages[j].Role == "assistant" {
			lastAssistant = &activeMessages[j]
			break
		}
	}
	if lastAssistant == nil {
		for j := len(allMessages) - 1; j >= 0; j-- {
			if allMessages[j].Role == "assistant" {
				lastAssistant = &allMessages[j]
				break
			}
		}
	}

	title := ""
	if hasExplicitTitle {
		title = explicitTitle
	} else if hasCached && cached.Title != "" {
		title = cached.Title
	} else {
		for _, m := range activeMessages {
			if t := TitleFromMessage(m); t != "" {
				title = t
				break
			}
		}
		if title == "" {
			for _, m := range allMessages {
				if t := TitleFromMessage(m); t != "" {
					title = t
					break
				}
			}
		}
	}

	provider := ""
	model := ""
	if hasCached {
		provider = cached.Provider
		model = cached.Model
	}
	if provider == "" && lastAssistant != nil {
		if lastAssistant.Meta != nil && lastAssistant.Meta.Provider != "" {
			provider = lastAssistant.Meta.Provider
		} else if lastAssistant.Native != nil {
			provider = lastAssistant.Native.Provider
		}
	}
	if model == "" && lastAssistant != nil {
		if lastAssistant.Meta != nil && lastAssistant.Meta.Model != "" {
			model = lastAssistant.Meta.Model
		} else if lastAssistant.Native != nil {
			model = lastAssistant.Native.Model
		}
	}

	if wsMode == "" {
		if cwd == "" {
			wsMode = types.WorkspaceModeNone
		} else {
			wsMode = types.WorkspaceModeCoding
		}
	}
	meta := SessionMeta{
		ID:            id,
		CreatedAt:     header.CreatedAt,
		UpdatedAt:     lastAt,
		Cwd:           cwd,
		WorkspaceMode: wsMode,
		ForkedFrom:    header.ForkedFrom,
		Title:         title,
		Provider:      provider,
		Model:         model,
		MessageCount:  len(activeMessages),
	}
	return LoadedSession{
		Meta:     meta,
		Messages: activeMessages,
		Tree:     tree,
		Skipped:  skipped,
	}, nil
}

// List returns saved sessions matching filter, sorted newest first.
func (s *SessionStore) List(filter ListFilter) ([]SessionMeta, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SessionMeta{}, nil
		}
		return nil, err
	}

	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(name, ".jsonl")
		if IsValidID(id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return []SessionMeta{}, nil
	}

	// Bounded concurrent read/load across ids
	const maxWorkers = 8
	workers := min(maxWorkers, len(ids))
	jobs := make(chan string, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)

	var mu sync.Mutex
	results := make([]SessionMeta, 0, len(ids))
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for id := range jobs {
				meta, ok := s.readMeta(id)
				if !ok {
					loaded, lerr := s.Load(id)
					if lerr != nil {
						continue
					}
					meta = loaded.Meta
				}
				if filter.Cwd != "" && !SameDir(meta.Cwd, filter.Cwd) {
					continue
				}
				mu.Lock()
				results = append(results, meta)
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		if results[i].UpdatedAt != results[j].UpdatedAt {
			return results[i].UpdatedAt > results[j].UpdatedAt
		}
		return results[i].ID > results[j].ID
	})
	return results, nil
}

// Latest returns the most recently updated session for cwd, or nil if none exist.
func (s *SessionStore) Latest(cwd string) (*SessionMeta, error) {
	list, err := s.List(ListFilter{Cwd: cwd})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	top := list[0]
	return &top, nil
}

// Rename persists a user-supplied title onto a saved session without altering UpdatedAt ordering.
func (s *SessionStore) Rename(id, rawTitle string) (SessionMeta, error) {
	jsonlPath, err := s.file(id, "jsonl")
	if err != nil {
		return SessionMeta{}, err
	}
	metaPath, err := s.file(id, "json")
	if err != nil {
		return SessionMeta{}, err
	}
	title := NormalizeTitle(rawTitle)
	if title == "" {
		return SessionMeta{}, NewError(ErrInvalid, "Session title cannot be empty.")
	}
	loaded, err := s.Load(id)
	if err != nil {
		return SessionMeta{}, err
	}
	if err := ensureFileEndsWithNewline(jsonlPath); err != nil {
		return SessionMeta{}, err
	}
	line, err := EncodeRecord(TitleRecord{
		Type:  "title",
		At:    time.Now().UnixMilli(),
		Title: title,
	})
	if err != nil {
		return SessionMeta{}, err
	}
	if err := appendBytes(jsonlPath, line); err != nil {
		return SessionMeta{}, err
	}
	meta := loaded.Meta
	meta.Title = title
	if err := writeMetaDisk(metaPath, meta); err != nil {
		return SessionMeta{}, err
	}
	return meta, nil
}

// Delete removes <id>.jsonl and its cached <id>.json.
func (s *SessionStore) Delete(id string) error {
	jsonlPath, err := s.file(id, "jsonl")
	if err != nil {
		return err
	}
	metaPath, err := s.file(id, "json")
	if err != nil {
		return err
	}
	if err := os.Remove(jsonlPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NewError(ErrNotFound, "No session with that id.")
		}
		return err
	}
	if err := os.Remove(metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *SessionStore) readMeta(id string) (SessionMeta, bool) {
	metaPath, err := s.file(id, "json")
	if err != nil {
		return SessionMeta{}, false
	}
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return SessionMeta{}, false
	}
	return ParseMeta(data, id)
}
