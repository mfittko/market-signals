package chat

import (
	"cmp"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type truthPost struct {
	ID           string             `json:"id"`
	CreatedAtISO string             `json:"createdAtISO"`
	Text         string             `json:"text"`
	URL          *string            `json:"url"`
	Engagement   map[string]float64 `json:"engagement"`
}

// truthSocialPosts mirrors ingest in scripts/fetch-trump-posts.mjs for archive JSON.
func truthSocialPosts(archive []byte, hours any, now time.Time) ([]truthPost, error) {
	var raw any
	if err := json.Unmarshal(archive, &raw); err != nil {
		return nil, err
	}
	if wrapper, ok := raw.(map[string]any); ok {
		raw = wrapper["posts"]
	}
	rows, _ := raw.([]any)
	lookback, _ := hours.(float64)
	if h, ok := hours.(int); ok {
		lookback = float64(h)
	}
	if lookback < 1 || lookback > 336 || math.Trunc(lookback) != lookback {
		lookback = 24
	}
	end := now.UnixMilli()
	start := end - int64(lookback)*time.Hour.Milliseconds()
	posts := []truthPost{}
	seen := make(map[string]bool)
	for _, row := range rows {
		p, _ := row.(map[string]any)
		id := postString(cmp.Or(p["id"], p["post_id"]))
		if id == "" || seen[id] {
			continue
		}
		date := cmp.Or(postString(p["created_at"]), postString(p["createdAt"]), postString(p["createdAtISO"]))
		created, err := time.Parse(time.RFC3339, date)
		if err != nil || created.UnixMilli() < start || created.UnixMilli() > end {
			continue
		}
		text := stripHTML(postString(cmp.Or(p["content"], p["text"])))
		if text == "" {
			continue
		}
		post := truthPost{
			ID:           id,
			CreatedAtISO: created.UTC().Format("2006-01-02T15:04:05.000Z"),
			Text:         text,
			Engagement: map[string]float64{
				"replies":    postCount(cmp.Or(p["replies_count"], p["replies"])),
				"reblogs":    postCount(cmp.Or(p["reblogs_count"], p["reblogs"])),
				"favourites": postCount(cmp.Or(p["favourites_count"], p["favourites"], p["likes"])),
			},
		}
		if url := cmp.Or(postString(p["url"]), postString(p["uri"])); url != "" {
			post.URL = &url
		}
		seen[id] = true
		posts = append(posts, post)
	}
	slices.SortStableFunc(posts, func(a, b truthPost) int {
		return strings.Compare(b.CreatedAtISO, a.CreatedAtISO)
	})
	return posts, nil
}

func postString(value any) string {
	if n, ok := value.(float64); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	s, _ := value.(string)
	return s
}

func postCount(value any) float64 {
	n, err := strconv.ParseFloat(strings.TrimSpace(postString(value)), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return n
}

var (
	postTags     = regexp.MustCompile(`<[^>]+>`)
	postEntities = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#39;", "'", "&apos;", "'", "&quot;", `"`)
	otherEntity  = regexp.MustCompile(`&[a-z]+;`)
)

func stripHTML(s string) string {
	s = postTags.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = postEntities.Replace(s)
	s = otherEntity.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}
