// Package source imports explicit, read-only Jira and Confluence selections.
package source

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
)

type IssueSource interface {
	Issue(context.Context, string) (contract.Document, error)
}
type PageSource interface {
	Page(context.Context, string) (contract.Document, error)
}
type Client struct {
	Endpoint  contract.Endpoint
	Transport http.RoundTripper
}

var issueKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*-[1-9][0-9]*$`)

func (c Client) get(ctx context.Context, path string, out any) error {
	return c.request(ctx, path, nil, out)
}
func (c Client) request(ctx context.Context, path string, payload any, out any) error {
	ep := c.Endpoint
	token := os.Getenv(ep.TokenEnv)
	if token == "" {
		return fmt.Errorf("missing %s", ep.TokenEnv)
	}
	method := "GET"
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		method = "POST"
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(ep.URL, "/")+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ep.Edition == "cloud" {
		email := os.Getenv(ep.EmailEnv)
		if email == "" {
			return fmt.Errorf("missing %s", ep.EmailEnv)
		}
		req.SetBasicAuth(email, token)
	} else {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := http.Client{Transport: c.Transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &Throttled{time.Duration(min(86400, max(1, wait))) * time.Second}
	}
	if out == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	if resp.StatusCode != 200 {
		return HTTPError(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil {
		return err
	}
	if len(data) > 2<<20 {
		return fmt.Errorf("source response exceeds 2 MiB")
	}
	return json.Unmarshal(data, out)
}
func (c Client) document(id, path, updated, body string, version int) (contract.Document, error) {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if id == "" || updated == "" || body == "" || len(body) > 1<<20 {
		return contract.Document{}, fmt.Errorf("missing source metadata or invalid content")
	}
	body = process.Redact(body, []string{os.Getenv(c.Endpoint.TokenEnv)})
	return contract.Document{ID: id, URL: strings.TrimRight(c.Endpoint.URL, "/") + path, Updated: updated, Version: version, Body: body, Hash: contract.Hash([]byte(body))}, nil
}
func (c Client) Issue(ctx context.Context, key string) (contract.Document, error) {
	var x struct {
		ID, Key string
		Fields  struct {
			Summary, Updated string
			Description      any
		}
	}
	if !issueKey.MatchString(key) {
		return contract.Document{}, fmt.Errorf("invalid Jira key")
	}
	api := "2"
	if c.Endpoint.Edition == "cloud" {
		api = "3"
	}
	if err := c.get(ctx, "/rest/api/"+api+"/issue/"+key+"?fields=summary,description,updated", &x); err != nil {
		return contract.Document{}, err
	}
	if !strings.EqualFold(x.Key, key) || x.Fields.Summary == "" {
		return contract.Document{}, fmt.Errorf("unexpected Jira issue")
	}
	text, ok := x.Fields.Description.(string)
	if !ok && x.Fields.Description != nil {
		raw, err := json.Marshal(x.Fields.Description)
		if err != nil {
			return contract.Document{}, err
		}
		text = string(raw)
	}
	return c.document(x.ID, "/browse/"+x.Key, x.Fields.Updated, x.Fields.Summary+"\n\n"+text, 0)
}
func (c Client) Page(ctx context.Context, id string) (contract.Document, error) {
	var page struct {
		ID, Title string
		Body      struct{ Storage struct{ Value string } }
		Version   struct {
			Number          int
			When, CreatedAt string
		}
	}
	if !regexp.MustCompile(`^[0-9]+$`).MatchString(id) {
		return contract.Document{}, fmt.Errorf("invalid page")
	}
	path := "/rest/api/content/" + id + "?expand=body.storage,version"
	if c.Endpoint.Edition == "cloud" {
		path = "/api/v2/pages/" + id + "?body-format=storage"
	}
	if err := c.get(ctx, path, &page); err != nil {
		return contract.Document{}, err
	}
	if page.ID != id || page.Version.Number < 1 || page.Body.Storage.Value == "" {
		return contract.Document{}, fmt.Errorf("unexpected Confluence page")
	}
	updated := page.Version.When
	if updated == "" {
		updated = page.Version.CreatedAt
	}
	return c.document(id, "/pages/viewpage.action?pageId="+id, updated, page.Title+"\n"+page.Body.Storage.Value, page.Version.Number)
}

func Load(ctx context.Context, s contract.Sources, key string) ([]contract.Document, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if s.Writeback || s.Related || s.Comments || s.Discover || len(s.AcceptanceFields) > 0 {
		return loadContext(ctx, s, nil, key)
	}
	var pages PageSource
	if s.Confluence != nil {
		pages = Client{Endpoint: *s.Confluence}
	}
	return collect(ctx, Client{Endpoint: s.Jira}, pages, key, s.Pages)
}
func collect(ctx context.Context, issues IssueSource, pages PageSource, key string, ids []string) ([]contract.Document, error) {
	issue, err := issues.Issue(ctx, key)
	if err != nil {
		return nil, err
	}
	docs := []contract.Document{issue}
	size := len(issue.Body)
	for _, id := range ids {
		page, err := pages.Page(ctx, id)
		if err != nil {
			return nil, err
		}
		size += len(page.Body)
		if size > 1<<20 {
			return nil, fmt.Errorf("source selection exceeds 1 MiB")
		}
		docs = append(docs, page)
	}
	return docs, nil
}
func Operation(in contract.CreateRun) string {
	in.OperationID = ""
	h := contract.Digest(in)
	return fmt.Sprintf("%s-%s-5%s-8%s-%s", h[:8], h[8:12], h[13:16], h[17:20], h[20:32])
}
