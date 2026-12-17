package feishu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCatalogSinglePageAndChildren(t *testing.T) {
	const space = "6946843325487906839"
	const api = "/open-apis/wiki/v2/spaces"
	var requests atomic.Int32
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" {
			t.Errorf("unexpected method %s", r.Method)
		}
		switch r.URL.RequestURI() {
		case api + "?page_size=50":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"space_id":"6946843325487906839","name":"  课程规划  ","description":"private"}],"has_more":true,"page_token":"next+/=="}}`)
		case api + "?page_size=50&page_token=next%2B%2F%3D%3D":
			fmt.Fprint(w, `{"code":0,"data":{"items":[],"has_more":false,"page_token":"ignored"}}`)
		case api + "/" + space + "/nodes?page_size=50":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"space_id":"6946843325487906839","node_token":"parent","obj_token":"private","obj_type":"docx","title":"大纲","has_child":true,"url":"https://elsewhere.invalid/"}]}}`)
		case api + "/" + space + "/nodes?page_size=50&page_token=part2&parent_node_token=parent":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"node_token":"node1","parent_node_token":"parent","obj_type":"sheet","title":"排期"},{"node_token":"node2","obj_type":"bitable"}]}}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	for i, tc := range []struct{ space, parent, cursor, expected string }{
		{"", "", "", `{"items":[{"id":"6946843325487906839","title":"课程规划","type":"space","hasChild":true}],"next":"next+/=="}`},
		{"", "", "next+/==", `{"items":[],"next":""}`},
		{space, "", "", `{"items":[{"id":"parent","title":"大纲","type":"docx","hasChild":true}],"next":""}`},
		{space, "parent", "part2", `{"items":[{"id":"node1","title":"排期","type":"sheet","hasChild":false},{"id":"node2","title":"未命名","type":"bitable","hasChild":false}],"next":""}`},
	} {
		page, err := c.Catalog(t.Context(), identity, tc.space, tc.parent, tc.cursor)
		encoded, _ := json.Marshal(page)
		if err != nil || string(encoded) != tc.expected || requests.Load() != int32(i+1) {
			t.Fatalf("page %d got %s, %v", i, encoded, err)
		}
	}
}

func TestCatalogValidatesBeforeSending(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) { t.Error("rejected catalog request reached the network") })
	for _, params := range [][3]string{
		{"my_library", "", ""}, {"../45", "", ""}, {"1/nodes", "", ""}, {"2%2F4", "", ""}, {"", "child", ""}, {"45", "a&b", ""}, {"45", "../", ""}, {"45", strings.Repeat("a", 129), ""}, {"", "", "abc\n"}, {"", "", "?x=1"}, {"", "", "x&page_size=100"}, {"", "", strings.Repeat("a", 513)},
	} {
		if _, err := c.Catalog(t.Context(), identity, params[0], params[1], params[2]); err != badCatalog {
			t.Errorf("unexpected validation result %v", err)
		}
	}
	if _, err := c.Catalog(t.Context(), "", "", "", ""); !IsTokenExpired(err) {
		t.Error("missing credential reached catalog")
	}
}

func TestCatalogFailsWithoutAdditionalRequests(t *testing.T) {
	overflow := strings.Repeat(`{"space_id":"1"},`, catalogPageSize) + `{"space_id":"2"}`
	for i, tc := range []struct {
		space, parent, cursor, body string
		want                        error
	}{
		{"", "", "", `{"code":99991672,"msg":"private"}`, denied},
		{"", "", "", `{"code":0,"data":{"items":[` + overflow + `]}}`, invalidResponse},
		{"", "", "", `{"code":0,"data":{"items":[{"space_id":"../../other"}]}}`, invalidResponse},
		{"", "", "", `{"code":0,"data":{"has_more":true}}`, invalidResponse},
		{"", "", "same", `{"code":0,"data":{"has_more":true,"page_token":"same"}}`, invalidResponse},
		{"", "", "", `{"code":0,"data":{"has_more":true,"page_token":"invalid&page_size=99"}}`, invalidResponse},
		{"45", "", "", `{"code":0,"data":{"items":[{"space_id":"46","node_token":"n","obj_type":"docx"}]}}`, invalidResponse},
		{"45", "parent", "", `{"code":0,"data":{"items":[{"parent_node_token":"other","node_token":"n","obj_type":"docx"}]}}`, invalidResponse},
		{"45", "", "", `{"code":0,"data":{"items":[{"node_token":"n/other","obj_type":"docx"}]}}`, invalidResponse},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			var calls atomic.Int32
			c := server(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, tc.body) })
			p, err := c.Catalog(t.Context(), identity, tc.space, tc.parent, tc.cursor)
			if err != tc.want || len(p.Items) != 0 || p.Next != "" || calls.Load() != 1 || strings.Contains(PublicError(err), "private") {
				t.Errorf("unexpected result %#v, %v", p, err)
			}
		})
	}
}
