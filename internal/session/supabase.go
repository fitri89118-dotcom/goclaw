package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type supabaseSessionStore struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func newSupabaseSessionStore() *supabaseSessionStore {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SUPABASE_URL")), "/")
	apiKey := strings.TrimSpace(os.Getenv("SUPABASE_SERVICE_ROLE_KEY"))
	if baseURL == "" || apiKey == "" { slog.Warn("Supabase session persistence disabled: SUPABASE_URL or SUPABASE_SERVICE_ROLE_KEY is missing"); return nil }
	slog.Info("Supabase session persistence enabled", "table", "goclaw_sessions", "history_limit", 100, "request_timeout", "8s")
	return &supabaseSessionStore{baseURL: baseURL, apiKey: apiKey, client: &http.Client{Timeout: 8 * time.Second}}
}

func (r *supabaseSessionStore) request(ctx context.Context, method, endpoint string, body io.Reader, prefer string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+"/rest/v1/"+endpoint, body)
	if err != nil { return nil, err }
	req.Header.Set("apikey", r.apiKey)
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Content-Type", "application/json")
	if prefer != "" { req.Header.Set("Prefer", prefer) }
	return r.client.Do(req)
}

func (r *supabaseSessionStore) load(agentID, key string) ([]SessionEntry, bool, error) {
	q := "goclaw_sessions?select=entries&agent_id=eq."+url.QueryEscape(agentID)+"&session_key=eq."+url.QueryEscape(key)+"&limit=1"
	resp, err := r.request(context.Background(), http.MethodGet, q, nil, "")
	if err != nil { return nil, false, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return nil,false,fmt.Errorf("Supabase GET status %d: %s",resp.StatusCode,string(b)) }
	var rows []struct { Entries []SessionEntry `json:"entries"` }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&rows); err != nil { return nil,false,err }
	if len(rows)==0 { return nil,false,nil }
	return rows[0].Entries,true,nil
}


type remoteSessionHistory struct { Key string `json:"session_key"`; Entries []SessionEntry `json:"entries"` }
func (r *supabaseSessionStore) listRecent(agentID, excludeKey string, limit int) ([]remoteSessionHistory,error) {
 q:="goclaw_sessions?select=session_key,entries&agent_id=eq."+url.QueryEscape(agentID)+"&order=last_activity.desc&limit="+fmt.Sprintf("%d",limit)
 resp,err:=r.request(context.Background(),http.MethodGet,q,nil,""); if err!=nil{return nil,err}; defer resp.Body.Close()
 if resp.StatusCode!=http.StatusOK {body,_:=io.ReadAll(io.LimitReader(resp.Body,4096));return nil,fmt.Errorf("Supabase history status %d: %s",resp.StatusCode,string(body))}
 var rows []remoteSessionHistory; if err:=json.NewDecoder(io.LimitReader(resp.Body,4*1024*1024)).Decode(&rows);err!=nil{return nil,err}
 out:=rows[:0];for _,row:=range rows{if row.Key!=excludeKey{out=append(out,row)}};return out,nil
}

func (r *supabaseSessionStore) save(sess *Session) error {
	entries := sess.Entries()
	if len(entries)>100 { entries=entries[len(entries)-100:] }
	var payload []byte
	for len(entries)>0 {
		body := map[string]any{"agent_id":sess.AgentID,"session_key":sess.Key,"entries":entries,"entry_count":len(entries),"last_activity":time.Now().UTC(),"updated_at":time.Now().UTC()}
		b,err:=json.Marshal(body); if err!=nil{return err}
		if len(b)<=500*1024 { payload=b; break }
		if len(entries)<=1 { return fmt.Errorf("session snapshot exceeds 500 KiB safety limit") }
		entries=entries[len(entries)/4:]
	}
	if len(payload)==0 { payload=[]byte(`{"agent_id":`+strconvQuote(sess.AgentID)+`,"session_key":`+strconvQuote(sess.Key)+`,"entries":[],"entry_count":0}`) }
	endpoint := "goclaw_sessions?on_conflict=agent_id,session_key"
	resp,err:=r.request(context.Background(),http.MethodPost,endpoint,bytes.NewReader(payload),"resolution=merge-duplicates,return=minimal")
	if err!=nil{return err}; defer resp.Body.Close()
	if resp.StatusCode<200 || resp.StatusCode>=300 { b,_:=io.ReadAll(io.LimitReader(resp.Body,4096)); return fmt.Errorf("Supabase upsert status %d: %s",resp.StatusCode,string(b)) }
	return nil
}

func strconvQuote(s string) string { b,_:=json.Marshal(s); return string(b) }


func (r *supabaseSessionStore) delete(agentID, key string) error {
	q := "goclaw_sessions?agent_id=eq." + url.QueryEscape(agentID) + "&session_key=eq." + url.QueryEscape(key)
	resp, err := r.request(context.Background(), http.MethodDelete, q, nil, "return=minimal")
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("Supabase session delete status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// rename copies the remote snapshot to the new key before deleting the old key.
// If the copy fails, the old remote record remains available for recovery.
func (r *supabaseSessionStore) rename(agentID, oldKey, newKey string) error {
	entries, found, err := r.load(agentID, oldKey)
	if err != nil { return err }
	if !found { return nil }
	sess := NewSession(agentID, newKey)
	for _, entry := range entries {
		sess.entries = append(sess.entries, entry)
		sess.entryMap[entry.ID] = &sess.entries[len(sess.entries)-1]
		sess.leafID = entry.ID
	}
	if err := r.save(sess); err != nil { return fmt.Errorf("copy renamed session to Supabase: %w", err) }
	if err := r.delete(agentID, oldKey); err != nil { return fmt.Errorf("remove old Supabase session after rename: %w", err) }
	return nil
}
