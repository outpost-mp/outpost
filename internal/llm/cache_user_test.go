package llm

import "testing"

func TestUserTextIsCutWhereTheCacheReachesTo(t *testing.T) {
	const mark = `"cache_control":{"type":"ephemeral"},`
	for _, x := range []struct {
		user string
		at   []int
		want string
	}{
		{"abc", nil, `"abc"`},
		{"abc", []int{3}, `[{` + mark + `"text":"abc","type":"text"}]`},
		{"abcd", []int{1, 3}, `[{` + mark + `"text":"a","type":"text"},{` + mark + `"text":"bc","type":"text"},{"text":"d","type":"text"}]`},
		{"abcde", []int{1, 2, 3, 4}, `[{"text":"a","type":"text"},{` + mark + `"text":"b","type":"text"},{` + mark + `"text":"c","type":"text"},{` + mark + `"text":"d","type":"text"},{"text":"e","type":"text"}]`},
		{"ab", []int{9}, `[{"text":"ab","type":"text"}]`}, // a place that is not there
	} {
		if got := js(claudeUser(Request{User: x.user, CacheAt: x.at})); got != x.want {
			t.Errorf("%q %v: %s", x.user, x.at, got)
		}
	}
	if got := js(openRouterUser(Request{User: "ab", CacheAt: []int{1}, Images: []Image{{Media: "image/png", B64: "QQ"}}})); got != `[{`+mark+`"text":"a","type":"text"},{"text":"b","type":"text"},{"image_url":{"url":"data:image/png;base64,QQ"},"type":"image_url"}]` {
		t.Error(got)
	}
}
