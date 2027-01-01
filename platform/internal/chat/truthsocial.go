package chat

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/news"
)

type truthPost struct {
	ID           string             `json:"id"`
	CreatedAtISO string             `json:"createdAtISO"`
	Text         string             `json:"text"`
	URL          *string            `json:"url"`
	Engagement   map[string]float64 `json:"engagement"`
}

const (
	postHours = 336 // the longest period of a question
	postStamp = "2006-01-02T15:04:05.000Z"
)

// ReadPosts returns the posts of the last 14 days in the archive JSON. An archive without one is an error, so a changed
// form of it does not replace the last good posts.
func ReadPosts(archive []byte, now time.Time) ([]byte, error) {
	posts, err := truthSocialPosts(archive, postHours, now)
	if err == nil && len(posts) == 0 {
		err = errors.New("no posts")
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(posts)
}

// choosePosts keeps the posts of the last hours in the JSON of a news.Kept.
func choosePosts(data []byte, hours int, now time.Time) (string, error) {
	var kept news.Kept
	if err := json.Unmarshal(data, &kept); err != nil {
		return "", err
	}
	var posts []truthPost
	if err := json.Unmarshal(kept.Items, &posts); err != nil {
		return "", err
	}
	since := now.Add(-time.Duration(hours) * time.Hour).UTC().Format(postStamp)
	posts = slices.DeleteFunc(posts, func(p truthPost) bool { return p.CreatedAtISO < since })
	out, err := withItems(kept, posts)
	return string(out), err
}

// truthSocialPosts returns the unique posts of the archive JSON from the last hours, newest first.
func truthSocialPosts(archive []byte, hours int, now time.Time) ([]truthPost, error) {
	var raw any
	if err := json.Unmarshal(archive, &raw); err != nil {
		return nil, err
	}
	if wrapper, ok := raw.(map[string]any); ok {
		raw = wrapper["posts"]
	}
	rows, _ := raw.([]any)
	end := now.UnixMilli()
	start := end - int64(hours)*time.Hour.Milliseconds()
	posts := []truthPost{}
	seen := make(map[string]bool)
	for _, row := range rows {
		p, _ := row.(map[string]any)
		id := postString(cmp.Or(p["id"], p["post_id"]))
		if id == "" || seen[id] {
			continue
		}
		date := cmp.Or(postString(p["created_at"]), postString(p["createdAt"]), postString(p["createdAtISO"]))
		date = strings.ToUpper(date)
		// Unlike Node, time.Parse accepts one-digit hours, comma fractions and offsets of +24:00 or +00:60.
		if !postTime.MatchString(date) {
			continue
		}
		created, err := time.Parse(time.RFC3339, date)
		if err != nil || created.UnixMilli() < start || created.UnixMilli() > end {
			continue
		}
		content := cmp.Or(p["content"], p["text"])
		if content == float64(0) {
			continue
		}
		text := stripHTML(postString(content))
		if text == "" {
			continue
		}
		post := truthPost{
			ID:           id,
			CreatedAtISO: created.UTC().Format(postStamp),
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
	s := strings.TrimFunc(postString(value), jsSpace)
	if strings.Contains(s, "_") {
		return 0
	}
	if len(s) >= 2 && s[0] == '0' && strings.ContainsRune("xXoObB", rune(s[1])) {
		n, err := strconv.ParseUint(s, 0, 64)
		if err != nil {
			return 0
		}
		return float64(n)
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return n
}

var (
	postTime     = regexp.MustCompile(`T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
	postTags     = regexp.MustCompile(`<[^>]+>`)
	postEntities = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#39;", "'", "&apos;", "'", "&quot;", `"`)
	otherEntity  = regexp.MustCompile(`&[a-z]+;`)
)

func jsSpace(r rune) bool {
	return r == '\ufeff' || (r != '\u0085' && unicode.IsSpace(r))
}

func stripHTML(s string) string {
	s = postTags.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = postEntities.Replace(s)
	s = otherEntity.ReplaceAllString(s, " ")
	return strings.Join(strings.FieldsFunc(s, jsSpace), " ")
}
