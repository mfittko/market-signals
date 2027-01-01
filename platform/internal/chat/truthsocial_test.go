package chat

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/news"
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
		posts, err := truthSocialPosts(archive, 24, fixture.Now)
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
	for _, tc := range []struct {
		hours any
		want  int
	}{
		{1, 1}, {float64(336), 336}, {12.0, 12},
		{nil, 24}, {0, 24}, {-1, 24}, {337, 24}, {1.5, 24}, {"1", 24}, {true, 24},
	} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now().Add(-time.Duration(tc.want) * time.Hour)
			posts, err := ReadPosts([]byte(`[{"id":0,"created_at":"`+start.UTC().Format(time.RFC3339)+`","text":"start"}]`), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			g := &ToolGateway{Archive: func(context.Context) ([]byte, error) {
				return json.Marshal(news.Kept{Missing: []string{}, LastRead: "then", Items: posts})
			}}
			args, _ := json.Marshal(map[string]any{"hours": tc.hours})
			checkTool(t, g, "truthsocial_posts", string(args), `{"missing":[],"lastRead":"then","items":`+string(posts)+`}`)
			time.Sleep(time.Millisecond)
			checkTool(t, g, "truthsocial_posts", string(args), `{"missing":[],"lastRead":"then","items":[]}`)
		})
	}
}

func TestReadPostsRefusesAnArchiveWithoutPosts(t *testing.T) {
	for _, archive := range []string{"[", "[]", "{}", `[{"id":1,"created_at":"2026-07-01T11:59:59Z","text":"too old"}]`} {
		if out, err := ReadPosts([]byte(archive), time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)); err == nil {
			t.Errorf("%s gives %s", archive, out)
		}
	}
}
