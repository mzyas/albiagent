package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	Folder string // only those that work in it, be it with others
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
func (s *SessionStore) Record(providerID, model string, roots []types.WorkspaceRoot, opts RecordingOptions) *Recording {
	now := time.Now().UnixMilli()
	ws := saveWorkspace(roots, opts.WorkspaceMode)
	sessID := NewSessionID()
	if strings.TrimSpace(opts.ID) != "" && IsValidID(opts.ID) {
		sessID = opts.ID
	}
	meta := SessionMeta{
		ID:             sessID,
		CreatedAt:      now,
		UpdatedAt:      now,
		SavedWorkspace: ws,
		ForkedFrom:     cloneForkOrigin(opts.ForkedFrom),
		Provider:       providerID,
		Model:          model,
	}
	return newRecording(s.Dir, meta, false, 0, opts)
}

// saveWorkspace is how the folders of a session are saved: the first one as cwd, and all of them only if there are
// several, which leaves the files of other sessions as they were before a session could have more than one.
func saveWorkspace(roots []types.WorkspaceRoot, mode types.WorkspaceMode) SavedWorkspace {
	roots = slices.Clone(roots)
	for i, r := range roots {
		abs, err := filepath.Abs(r.Path)
		if err != nil {
			abs = filepath.Clean(r.Path)
		}
		roots[i].Path = abs
	}
	ws := SavedWorkspace{Cwd: types.RootsCwd(roots)}
	ws.WorkspaceMode = storedWorkspaceMode(mode, ws.Cwd)
	if len(roots) > 1 {
		ws.Roots = roots
	}
	return ws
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
	roots []types.WorkspaceRoot,
	tree types.SessionTreeState,
	forkedFrom types.ForkOrigin,
	opts RecordingOptions,
) (*Recording, error) {
	ws := saveWorkspace(roots, opts.WorkspaceMode)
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
		Type:           "session",
		V:              FormatVersion,
		ID:             newID,
		CreatedAt:      now,
		SavedWorkspace: ws,
		ForkedFrom:     origin,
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
		ID:             newID,
		CreatedAt:      now,
		UpdatedAt:      now,
		SavedWorkspace: ws,
		ForkedFrom:     origin,
		Title:          title,
		Provider:       providerID,
		Model:          model,
		MessageCount:   len(activeMsgs),
	}
	opts.WorkspaceMode = ws.WorkspaceMode
	opts.ForkedFrom = origin
	rec := newRecording(s.Dir, meta, true, len(activeMsgs), opts)
	if err := rec.writeMeta(meta); err != nil {
		rec.Stop()
		_ = os.Remove(jsonlPath)
		return nil, err
	}
	return rec, nil
}

// Resume creates a Recording that appends new events to an already-saved session file. roots and opts.WorkspaceMode are
// the workspace the session goes on in; one that differs from meta's is saved right away.
func (s *SessionStore) Resume(providerID, model string, roots []types.WorkspaceRoot, meta SessionMeta, activeCount int, opts RecordingOptions) (*Recording, error) {
	if err := AssertValidID(meta.ID); err != nil {
		return nil, err
	}
	if providerID != "" {
		meta.Provider = providerID
	}
	if model != "" {
		meta.Model = model
	}
	rec := newRecording(s.Dir, meta, true, activeCount, opts)
	rec.UpdateWorkspace(roots, opts.WorkspaceMode)
	return rec, nil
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

	headerLine, body, _ := bytes.Cut(bytes.TrimLeft(rawBytes, " \t\r\n"), []byte("\n"))
	header, err := ParseHeader(string(headerLine), id)
	if err != nil {
		return LoadedSession{}, err
	}

	nodes := make(map[string]*types.HistoryNode)
	nodeOrder := make([]string, 0)
	var allMessages []types.Message
	var headID *string
	skipped := 0
	lastAt := header.CreatedAt
	ws := header.SavedWorkspace
	explicitTitle := ""
	hasExplicitTitle := false

	addNode := func(n *types.HistoryNode) {
		if _, exists := nodes[n.ID]; !exists {
			nodeOrder = append(nodeOrder, n.ID)
		}
		nodes[n.ID] = n
	}

	// A parent that is not in the tree (its line was skipped) is replaced by the head, so the branch stays whole.
	parentOf := func(want *string) *string {
		if want != nil && nodes[*want] == nil {
			return headID
		}
		return want
	}

	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		recAny, ok := ParseRecord(line)
		if !ok {
			if damagedRoots(line) {
				return LoadedSession{}, errDamagedRoots
			}
			skipped++
			continue
		}
		switch rec := recAny.(type) {
		case MessageRecord:
			lastAt = rec.At
			addNode(&types.HistoryNode{
				ID:          rec.ID,
				ParentID:    parentOf(rec.ParentID),
				At:          rec.At,
				Message:     rec.Message,
				ResetBranch: rec.Message.Kind == "compaction",
			})
			h := rec.ID
			headID = &h
			allMessages = append(allMessages, rec.Message)

		case CompactionRecord:
			lastAt = rec.At
			addNode(&types.HistoryNode{
				ID:          rec.ID,
				ParentID:    parentOf(rec.ParentID),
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
					OriginID: k.OriginID,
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
			ws = rec.SavedWorkspace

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

	meta := SessionMeta{
		ID:             id,
		CreatedAt:      header.CreatedAt,
		UpdatedAt:      lastAt,
		SavedWorkspace: ws,
		ForkedFrom:     header.ForkedFrom,
		Title:          title,
		Provider:       provider,
		Model:          model,
		MessageCount:   len(activeMessages),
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
				if filter.Folder != "" && !fsutil.ContainsDir(types.RootPaths(meta.Workspace()), filter.Folder) {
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

// Latest returns the most recently updated session that works in exactly these folders, or nil if none exist. Without
// any folders, it is the latest session without a workspace.
func (s *SessionStore) Latest(folders []string) (*SessionMeta, error) {
	list, err := s.List(ListFilter{})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(meta SessionMeta) bool { return types.SameFolders(meta.Workspace(), folders) })
	if i < 0 {
		return nil, nil
	}
	return &list[i], nil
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

// Has reports whether a session with that id is saved.
func (s *SessionStore) Has(id string) bool {
	path, err := s.file(id, "jsonl")
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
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
