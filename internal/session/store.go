package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SessionInfo describes a session without loading its full contents.
type SessionInfo struct {
	Key          string    `json:"key"`
	CreatedAt    time.Time `json:"createdAt"`
	LastActivity time.Time `json:"lastActivity"`
	EntryCount   int       `json:"entryCount"`
}

// Store handles JSONL file I/O for sessions.
type HistoryMatch struct { SessionKey string; Role string; Timestamp int64; Text string; Score int }

type Store struct {
	baseDir string
	mu      sync.Mutex
	remote  *supabaseSessionStore
}

// NewStore creates a new session store.
func NewStore(baseDir string) *Store {
	return &Store{baseDir: baseDir, remote: newSupabaseSessionStore()}
}

// sessionDir returns the directory for a given agent's sessions.
func (s *Store) sessionDir(agentID string) string {
	return filepath.Join(s.baseDir, agentID)
}

// sessionPath returns the file path for a session.
func (s *Store) sessionPath(agentID, key string) string {
	return filepath.Join(s.sessionDir(agentID), key+".jsonl")
}

// Load reads a session from its JSONL file.
func (s *Store) Load(agentID, key string) (*Session, error) {
	if s.remote != nil {
		if entries, found, err := s.remote.load(agentID, key); err == nil && found && len(entries) > 0 {
			sess := NewSession(agentID, key); sess.SetStore(s)
			for _, entry := range entries { sess.entries = append(sess.entries, entry); sess.entryMap[entry.ID] = &sess.entries[len(sess.entries)-1]; sess.leafID = entry.ID }
			s.persistLocal(sess)
			slog.Info("session restored from Supabase", "agent", agentID, "key", key, "entries", len(entries))
			return sess, nil
		} else if err != nil { slog.Warn("Supabase session restore failed; using local cache", "error", err) }
	}
	path := s.sessionPath(agentID, key)

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			sess := NewSession(agentID, key)
			sess.SetStore(s)
			return sess, nil
		}
		return nil, fmt.Errorf("open session file: %w", err)
	}
	defer f.Close()

	sess := NewSession(agentID, key)
	sess.SetStore(s)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024) // 10MB max line

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var entry SessionEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			slog.Warn("skipping malformed session entry", "error", err)
			continue
		}

		// Add to session without re-persisting
		sess.entries = append(sess.entries, entry)
		sess.entryMap[entry.ID] = &sess.entries[len(sess.entries)-1]
		sess.leafID = entry.ID
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read session file: %w", err)
	}

	if s.remote != nil && len(sess.entries) > 0 {
		if err := s.remote.save(sess); err != nil { slog.Warn("initial Supabase session backup failed", "agent", agentID, "key", key, "error", err) }
	}
	return sess, nil
}

// AppendEntry writes a single entry to the session's JSONL file.
func (s *Store) AppendEntry(sess *Session, entry SessionEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.sessionDir(sess.AgentID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Error("failed to create session dir", "error", err)
		return
	}

	path := s.sessionPath(sess.AgentID, sess.Key)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		slog.Error("failed to open session file", "error", err)
		return
	}
	defer f.Close()

	data, err := json.Marshal(entry)
	if err != nil {
		slog.Error("failed to marshal session entry", "error", err)
		return
	}

	data = append(data, '\n')
	if _, err := f.Write(data); err != nil {
		slog.Error("failed to write session entry", "error", err)
	}
	if s.remote != nil {
		if err := s.remote.save(sess); err != nil {
			slog.Error("Supabase session backup failed", "agent", sess.AgentID, "key", sess.Key, "error", err)
		}
	}
}


func (s *Store) SearchHistory(agentID, excludeKey, query string, limit int) []HistoryMatch {
 query = strings.ToLower(strings.TrimSpace(query))
 if query == "" || limit <= 0 { return nil }; if limit > 3 { limit = 3 }; if len(query)>512 { query=query[:512] }
 terms := strings.FieldsFunc(query, func(r rune) bool { return !(r>='a' && r<='z' || r>='0' && r<='9') })
 if len(terms)==0 { return nil }
 type candidate struct { key string; entries []SessionEntry }
 var candidates []candidate; seen:=map[string]bool{}
 files,err:=os.ReadDir(s.sessionDir(agentID))
 if err==nil { count:=0; for i:=len(files)-1;i>=0 && count<20;i-- { f:=files[i]; if f.IsDir() || !strings.HasSuffix(f.Name(),".jsonl") {continue}; key:=strings.TrimSuffix(f.Name(),".jsonl"); if key==excludeKey {continue}
 data,e:=os.ReadFile(filepath.Join(s.sessionDir(agentID),f.Name())); if e!=nil || len(data)>512*1024 {continue}
 var es []SessionEntry; for _,line:=range strings.Split(string(data),"\n") { var ent SessionEntry; if json.Unmarshal([]byte(line),&ent)==nil {es=append(es,ent)} }
 candidates=append(candidates,candidate{key,es}); seen[key]=true; count++
 }}
 if s.remote!=nil { rows,e:=s.remote.listRecent(agentID,excludeKey,20); if e==nil {for _,row:=range rows {if !seen[row.Key] {candidates=append(candidates,candidate{row.Key,row.Entries})}}} else {slog.Debug("cross-session Supabase search unavailable","error",e)} }
 var out []HistoryMatch
 for _,c:=range candidates { for _,ent:=range c.entries { if ent.Type!=EntryTypeMessage || (ent.Role!="user" && ent.Role!="assistant") {continue}; var msg MessageData; if json.Unmarshal(ent.Data,&msg)!=nil {continue}; low:=strings.ToLower(msg.Text); score:=0; for _,term:=range terms {if strings.Contains(low,term){score++}}; if score==0 {continue}; t:=strings.TrimSpace(msg.Text); if len(t)>700 {t=t[:700]+"…"}; out=append(out,HistoryMatch{c.key,ent.Role,ent.Timestamp,t,score}) } }
 sort.SliceStable(out,func(i,j int)bool{if out[i].Score!=out[j].Score{return out[i].Score>out[j].Score};return out[i].Timestamp>out[j].Timestamp})
 if len(out)>limit {out=out[:limit]}; return out
}

// Create creates an empty session file on disk so it shows up in List.
func (s *Store) Create(agentID, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.sessionDir(agentID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create session dir: %w", err)
	}

	path := s.sessionPath(agentID, key)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create session file: %w", err)
	}
	return f.Close()
}

// List returns metadata for all sessions belonging to the given agent.
func (s *Store) List(agentID string) ([]SessionInfo, error) {
	dir := s.sessionDir(agentID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read session dir: %w", err)
	}

	var sessions []SessionInfo
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}

		key := strings.TrimSuffix(entry.Name(), ".jsonl")
		path := filepath.Join(dir, entry.Name())

		info := SessionInfo{Key: key}

		// Count lines and extract timestamps from first/last entries
		f, err := os.Open(path)
		if err != nil {
			continue
		}

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 1*1024*1024)
		var firstTS, lastTS int64
		lineCount := 0
		for scanner.Scan() {
			line := scanner.Bytes()
			if len(line) == 0 {
				continue
			}
			lineCount++
			var partial struct {
				Timestamp int64 `json:"timestamp"`
			}
			if json.Unmarshal(line, &partial) == nil && partial.Timestamp > 0 {
				if firstTS == 0 {
					firstTS = partial.Timestamp
				}
				lastTS = partial.Timestamp
			}
		}
		f.Close()

		info.EntryCount = lineCount
		if firstTS > 0 {
			info.CreatedAt = time.Unix(firstTS, 0)
		} else {
			// Fall back to file modification time
			if fi, err := entry.Info(); err == nil {
				info.CreatedAt = fi.ModTime()
			}
		}
		if lastTS > 0 {
			info.LastActivity = time.Unix(lastTS, 0)
		} else {
			info.LastActivity = info.CreatedAt
		}

		sessions = append(sessions, info)
	}

	return sessions, nil
}

// Exists checks whether a session file exists for the given agent and key.
func (s *Store) Exists(agentID, key string) bool {
	path := s.sessionPath(agentID, key)
	_, err := os.Stat(path)
	return err == nil
}

// Rename renames a session file from oldKey to newKey.
func (s *Store) Rename(agentID, oldKey, newKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	oldPath := s.sessionPath(agentID, oldKey)
	newPath := s.sessionPath(agentID, newKey)

	if _, err := os.Stat(oldPath); os.IsNotExist(err) {
		return fmt.Errorf("session %q does not exist", oldKey)
	}
	if _, err := os.Stat(newPath); err == nil {
		return fmt.Errorf("session %q already exists", newKey)
	}

	if err := os.Rename(oldPath, newPath); err != nil {
		return err
	}
	if s.remote != nil {
		if err := s.remote.rename(agentID, oldKey, newKey); err != nil {
			slog.Error("Supabase session rename failed; old cloud copy retained when possible", "agent", agentID, "old_key", oldKey, "new_key", newKey, "error", err)
			return fmt.Errorf("session renamed locally but Supabase rename failed: %w", err)
		}
	}
	return nil
}

// Delete removes a session's JSONL file and its remote snapshot.
func (s *Store) Delete(agentID, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	path := s.sessionPath(agentID, key)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove session file: %w", err)
	}
	if s.remote != nil {
		if err := s.remote.delete(agentID, key); err != nil {
			return fmt.Errorf("session deleted locally but Supabase cleanup failed: %w", err)
		}
	}
	return nil
}

// Rewrite replaces the entire session JSONL file with the current entries.
// Used after compaction to replace the old file.
func (s *Store) Rewrite(sess *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.sessionDir(sess.AgentID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Error("failed to create session dir", "error", err)
		return
	}

	path := s.sessionPath(sess.AgentID, sess.Key)

	f, err := os.Create(path)
	if err != nil {
		slog.Error("failed to create session file for rewrite", "error", err)
		return
	}
	defer f.Close()

	w := bufio.NewWriter(f)
	for _, entry := range sess.Entries() {
		data, err := json.Marshal(entry)
		if err != nil {
			slog.Error("failed to marshal session entry", "error", err)
			continue
		}
		w.Write(data)
		w.WriteByte('\n')
	}

	if err := w.Flush(); err != nil {
		slog.Error("failed to flush session file", "error", err)
	}
	if s.remote != nil {
		if err := s.remote.save(sess); err != nil {
			slog.Error("Supabase session rewrite backup failed", "agent", sess.AgentID, "key", sess.Key, "error", err)
		}
	}
}

// persistLocal writes a remote snapshot to the local cache without invoking
// the remote persistence path again.
func (s *Store) persistLocal(sess *Session) {
	dir := s.sessionDir(sess.AgentID)
	if err := os.MkdirAll(dir, 0o755); err != nil { return }
	f, err := os.Create(s.sessionPath(sess.AgentID, sess.Key))
	if err != nil { return }
	defer f.Close()
	w := bufio.NewWriter(f)
	for _, entry := range sess.Entries() {
		data, err := json.Marshal(entry)
		if err != nil { continue }
		_, _ = w.Write(data)
		_ = w.WriteByte('\n')
	}
	_ = w.Flush()
}
