package persistence

import (
	"bytes"\n\t"crypto/sha256"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"os"
	"strings"
	"time"
)

// Store persists GoClaw runtime state in Supabase using the server-side Data API.
// It is intentionally small and uses only the standard library.
type Store struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func NewStore() *Store {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SUPABASE_URL")), "/")
	apiKey := strings.TrimSpace(os.Getenv("SUPABASE_SERVICE_ROLE_KEY"))
	if baseURL == "" || apiKey == "" {
		return nil
	}
	return &Store{baseURL: baseURL, apiKey: apiKey, client: &http.Client{Timeout: 8 * time.Second}}
}

func (s *Store) request(ctx context.Context, method, table, query string, body any, prefer string) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil { return nil, err }
		reader = bytes.NewReader(data)
	}
	endpoint := s.baseURL + "/rest/v1/" + table
	if query != "" { endpoint += "?" + query }
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil { return nil, err }
	req.Header.Set("apikey", s.apiKey)
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")
	if prefer != "" { req.Header.Set("Prefer", prefer) }
	return s.client.Do(req)
}

type CronJob struct {
	Name string `json:"job_name"`
	Schedule string `json:"schedule"`
	Prompt string `json:"prompt"`
	Paused bool `json:"paused"`
}

func (s *Store) LoadCronJobs() ([]CronJob, error) {
	if s == nil { return nil, nil }
	resp, err := s.request(context.Background(), http.MethodGet, "goclaw_cron_jobs", "select=job_name,schedule,prompt,paused&order=job_name.asc", nil, "")
	if err != nil { return nil, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return nil, fmt.Errorf("Supabase cron load status %d: %s",resp.StatusCode,string(b)) }
	var jobs []CronJob
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&jobs); err != nil { return nil, err }
	if len(jobs) > 50 { jobs = jobs[:50] }
	return jobs, nil
}

func (s *Store) SaveCronJob(job CronJob) error {
	if s == nil { return nil }
	resp, err := s.request(context.Background(), http.MethodPost, "goclaw_cron_jobs", "on_conflict=job_name", job, "resolution=merge-duplicates,return=minimal")
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return fmt.Errorf("Supabase cron save status %d: %s",resp.StatusCode,string(b)) }
	return nil
}

func (s *Store) DeleteCronJob(name string) error {
	if s == nil { return nil }
	query := "job_name=eq." + url.QueryEscape(name)
	resp, err := s.request(context.Background(), http.MethodDelete, "goclaw_cron_jobs", query, nil, "return=minimal")
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return fmt.Errorf("Supabase cron delete status %d: %s",resp.StatusCode,string(b)) }
	return nil
}

type MemoryEntry struct {
	ID string `json:"id"`
	Title string `json:"title"`
	Content string `json:"content"`
	ModTime time.Time `json:"mod_time"`
}

type memoryBackup struct {
	BackupID string `json:"backup_id"`
	Entries []MemoryEntry `json:"entries"`
	EntryCount int `json:"entry_count"`
	Checksum string `json:"checksum"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) LoadMemoryBackup() ([]MemoryEntry, error) {
	if s == nil { return nil, nil }
	resp, err := s.request(context.Background(), http.MethodGet, "goclaw_memory_backups", "select=entries,checksum&backup_id=eq.primary&limit=1", nil, "")
	if err != nil { return nil, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return nil, fmt.Errorf("Supabase memory backup load status %d: %s",resp.StatusCode,string(b)) }
	var rows []memoryBackup
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&rows); err != nil { return nil, err }
	if len(rows) == 0 { return nil, nil }
	if len(rows[0].Entries) > 1000 { return nil, fmt.Errorf("memory backup exceeds 1000-entry safety limit") }
	raw, err := json.Marshal(rows[0].Entries)
	if err != nil { return nil, err }
	if rows[0].Checksum != "" && sha256Sum(raw) != rows[0].Checksum { return nil, fmt.Errorf("memory backup checksum mismatch") }
	return rows[0].Entries, nil
}

func (s *Store) SaveMemoryBackup(entries []MemoryEntry) error {
	if s == nil { return nil }
	sort.Slice(entries, func(i, j int) bool { return entries[i].ModTime.Before(entries[j].ModTime) })
	if len(entries) > 1000 { entries = entries[len(entries)-1000:] }
	backup := memoryBackup{BackupID:"primary", Entries:entries, EntryCount:len(entries), UpdatedAt:time.Now().UTC()}
	data, err := json.Marshal(entries)
	if err != nil { return err }
	sum := sha256Sum(data)
	backup.Checksum = sum
	body, err := json.Marshal(backup)
	if err != nil { return err }
	if len(body) > 1500*1024 { return fmt.Errorf("memory backup exceeds 1.5 MiB safety limit") }
	resp, err := s.request(context.Background(), http.MethodPost, "goclaw_memory_backups", "on_conflict=backup_id", backup, "resolution=merge-duplicates,return=minimal")
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return fmt.Errorf("Supabase memory backup save status %d: %s",resp.StatusCode,string(b)) }
	return nil
}

func (s *Store) Ping() error {
	if s == nil { return fmt.Errorf("Supabase persistence is not configured") }
	resp, err := s.request(context.Background(), http.MethodGet, "goclaw_sessions", "select=agent_id&limit=1", nil, "")
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { b,_:=io.ReadAll(io.LimitReader(resp.Body,2048)); return fmt.Errorf("Supabase health status %d: %s",resp.StatusCode,string(b)) }
	return nil
}

func sha256Sum(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}
