package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/matta-kelly/crate/internal/limit"
)

// release is the part of a GitHub release crate reads.
type release struct {
	ID        int64  `json:"id"`
	TagName   string `json:"tag_name"`
	Draft     bool   `json:"draft"`
	HTMLURL   string `json:"html_url"`
	UploadURL string `json:"upload_url"`
	Assets    []struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"assets"`
}

// Release makes the GitHub release of tag in repo (owner/name) carry the file name, data, and publishes it, so a
// workflow on `release: published` starts with the file there. The tag must be on GitHub already: a release of a tag
// GitHub does not have would make the tag itself, from the default branch. The release is made a draft, the file put
// on it, and only then published. A draft an earlier try left is taken up where it stopped, and a release published
// with the file already is left as it is, so a call again changes nothing. Its URL.
func Release(ctx context.Context, repo, tag, name string, data []byte) (string, error) {
	// the upload is a push: its limit is the registry's, not one call's
	ctx, cancel := context.WithTimeout(ctx, limit.Push())
	defer cancel()
	token, err := Token(ctx, repo)
	if err != nil {
		return "", err
	}
	rel, err := findRelease(ctx, repo, tag, token)
	if err != nil {
		return "", err
	}
	if rel == nil {
		rel = &release{}
		body := map[string]any{"tag_name": tag, "name": tag, "draft": true}
		if err := send(ctx, http.MethodPost, api()+"/repos/"+repo+"/releases", token, "application/json", jsonBody(body),
			http.StatusCreated, rel); err != nil {
			return "", fmt.Errorf("the release of %s: %w", tag, err)
		}
	}
	uploaded := false
	for _, a := range rel.Assets {
		if a.Name != name {
			continue
		}
		if a.State == "uploaded" {
			uploaded = true
			continue
		}
		// an upload that stopped half way leaves its asset, which holds the name until it is deleted
		if err := send(ctx, http.MethodDelete, api()+"/repos/"+repo+"/releases/assets/"+strconv.FormatInt(a.ID, 10), token,
			"", nil, http.StatusNoContent, nil); err != nil {
			return "", fmt.Errorf("the half upload of %s on %s: %w", name, tag, err)
		}
	}
	if !uploaded {
		if !rel.Draft {
			return "", fmt.Errorf("the release of %s is published without %s: crate puts a file only on a draft, so a workflow never starts without it", tag, name)
		}
		upload, _, _ := strings.Cut(rel.UploadURL, "{")
		if err := send(ctx, http.MethodPost, upload+"?name="+url.QueryEscape(name), token, "application/gzip", data,
			http.StatusCreated, nil); err != nil {
			return "", fmt.Errorf("the upload of %s to %s: %w", name, tag, err)
		}
	}
	if rel.Draft {
		if err := send(ctx, http.MethodPatch, api()+"/repos/"+repo+"/releases/"+strconv.FormatInt(rel.ID, 10), token,
			"application/json", jsonBody(map[string]any{"draft": false}), http.StatusOK, rel); err != nil {
			return "", fmt.Errorf("the publish of the release of %s: %w", tag, err)
		}
	}
	return rel.HTMLURL, nil
}

// findRelease is tag's release in repo, a draft too, or nil for none. GitHub's lookup by tag finds no draft, so it
// reads the newest releases.
func findRelease(ctx context.Context, repo, tag, token string) (*release, error) {
	var rels []release
	if err := send(ctx, http.MethodGet, api()+"/repos/"+repo+"/releases?per_page=100", token, "", nil, http.StatusOK,
		&rels); err != nil {
		return nil, fmt.Errorf("the releases of %s: %w", repo, err)
	}
	for i := range rels {
		if rels[i].TagName == tag {
			return &rels[i], nil
		}
	}
	return nil, nil
}

func jsonBody(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

// send makes one call to GitHub with the installation's token, and decodes the answer into out, when out is not nil
// and the status is want.
func send(ctx context.Context, method, target, token, contentType string, body []byte, want int, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
