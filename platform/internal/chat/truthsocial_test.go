package chat

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestTruthSocialPostsMatchesNode(t *testing.T) {
	recording, err := os.ReadFile("testdata/archive.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Now      time.Time
		Posts    json.RawMessage
		Expected []any
	}
	if err := json.Unmarshal(recording, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, archive := range [][]byte{recording, fixture.Posts} {
		posts, err := truthSocialPosts(archive, nil, fixture.Now)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(posts)
		if err != nil {
			t.Fatal(err)
		}
		var got []any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, fixture.Expected) {
			t.Errorf("unexpected posts: %s", data)
		}
	}
}

func TestTruthSocialPostsLookback(t *testing.T) {
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		hours any
		want  int
	}{
		{1, 1}, {float64(336), 336}, {12.0, 12},
		{nil, 24}, {0, 24}, {-1, 24}, {337, 24}, {1.5, 24}, {"1", 24}, {true, 24},
	} {
		start := now.Add(-time.Duration(tc.want) * time.Hour)
		archive := []byte(`[{"id":0,"created_at":"` + start.Format(time.RFC3339) + `","text":"start"}]`)
		for _, offset := range []time.Duration{0, time.Millisecond} {
			posts, err := truthSocialPosts(archive, tc.hours, now.Add(offset))
			if err != nil {
				t.Fatal(err)
			}
			if posts == nil || (len(posts) == 1) != (offset == 0) {
				t.Errorf("hours=%#v offset=%v: got %#v", tc.hours, offset, posts)
			}
		}
	}
}

func TestTruthSocialPostsMalformedArchive(t *testing.T) {
	if _, err := truthSocialPosts([]byte("["), nil, time.Time{}); err == nil {
		t.Fatal("expected invalid JSON error")
	}
}
