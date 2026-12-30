package web

import (
	"bytes"
	"context"
	"io"
	"itchgrep/internal/cache"
	"itchgrep/internal/web/templates"
	"net/http"
	"time"

	"github.com/a-h/templ"
)

// HandleTags serves /tags: every tag at or above templates.MinIndexedListings,
// grouped by first letter, each a plain link to its page. It is the crawlable
// index of the tag pages, and a way for a visitor without scripting to browse
// them.
//
// The list is built from the cache's tag counts, with no search behind it, and
// rendered once per dataset generation into the body cache; a request renders
// the frame around it and writes the shared body, so a few thousand tags cost
// no more per request than any other page. It is cacheable like the other
// pages that come from the data: Last-Modified is the later of the data time
// and this process's start, so a publish or a deploy that changes the text
// revalidates, and the edge holds it for edgeMaxAge at most.
func (h *handler) HandleTags(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	if stamp.IsZero() {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, cache.ErrNotReady))
		shell := h.shell(templates.PageTags)
		shell.Heading = "All Tags"
		templates.Layout(templates.TagsTitle, shell, templates.NotReady()).Render(r.Context(), w)
		return
	}

	body, err := h.bodies.get(r.Context(), h.bodyGeneration(), "tags-index", func(ctx context.Context) ([]byte, error) {
		tags := h.indexableTags()
		var buf bytes.Buffer
		if err := templates.TagIndex(templates.GroupTags(tags), len(tags)).Render(ctx, &buf); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	})
	if err != nil {
		logFailure("Error rendering /tags", err)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Tags temporarily unavailable", failStatus(w, err))
		return
	}

	h.cacheable(w, stamp)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(heavyDeadline(len(body))))
	shared := templ.ComponentFunc(func(_ context.Context, out io.Writer) error {
		_, err := out.Write(body)
		return err
	})
	shell := h.indexable(templates.PageTags, "/tags", templates.TagsDescription())
	shell.Meta.JSONLD = templates.TagsJSONLD(templates.TagsTitle, templates.TagsDescription())
	templates.Layout(templates.TagsTitle, shell, shared).Render(r.Context(), w)
}
