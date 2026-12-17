package feishu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const sheetURL = "https://class.feishu.cn/sheets/Book"

func sheetServer(t *testing.T, structure string, cells func(string) string) *Client {
	t.Helper()
	return server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == docPathAPI {
			docResponse(w, `<title>文档</title><p>正文</p><sheet token="Book" sheet-id="tab" range="B1:C2"/><p>结束</p>`)
			return
		}
		if r.URL.RequestURI() == "/open-apis/wiki/v2/spaces/get_node?token=Node" {
			reply(w, map[string]any{"node": map[string]string{"obj_type": "sheet", "obj_token": "Book"}})
			return
		}
		if r.URL.Path != "/open-apis/sheet_ai/v2/spreadsheets/Book/tools/invoke_read" || r.Method != "POST" {
			t.Errorf("unexpected sheet API %s", r.URL)
		}
		var body map[string]string
		var data struct {
			ID     string `json:"excel_id"`
			Sheet  string `json:"sheet_id"`
			Ranges []string
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || json.Unmarshal([]byte(body["input"]), &data) != nil || data.ID != "Book" {
			t.Error("wrong sheet request")
			return
		}
		switch body["tool_name"] {
		case "get_workbook_structure":
			if structure == "" {
				t.Error("unexpected enumeration")
			}
			reply(w, map[string]string{"output": structure})
		case "get_cell_ranges":
			if data.Sheet != "tab" || len(data.Ranges) != 1 {
				t.Error("unexpected sheet or range count")
				return
			}
			out := cells(data.Ranges[0])
			if out == "denied" {
				w.WriteHeader(403)
				return
			}
			reply(w, map[string]string{"output": out})
		default:
			t.Error("unexpected sheet tool")
		}
	})
}

const structure = `{"title":"课程计划","sheets":[{"sheet_id":"hidden","hidden":true},{"sheet_id":"tab","sheet_name":"课表","row_count":120,"column_count":8}]}`
const grid = `{"ranges":[{"actual_range":"B1:C2","cells":[[{"value":"列一"},{"value":"列二"}],[{"value":"007"},{"value":9007199254740993}]]}]}`

func TestSheetSelectors(t *testing.T) {
	for _, src := range []string{sheetURL + "?sheet=tab&range=B1:C2", "https://class.feishu.cn/wiki/Node?sheet=tab&range=B1%3AC2", docURL} {
		t.Run(src, func(t *testing.T) {
			meta := structure
			if src == docURL {
				meta = ""
			}
			var count atomic.Int32
			c := sheetServer(t, meta, func(a string) string {
				if a != "B1:C2" {
					t.Errorf("out of requested area %q", a)
				}
				count.Add(1)
				return grid
			})
			got, err := c.Read(t.Context(), identity, src)
			if err != nil || got.Partial || len(got.Items) != 1 || got.Items[0].Kind != "table" || !strings.Contains(got.Text, "| 007 | 9007199254740993 |") || count.Load() != 1 {
				t.Fatalf("got %#v, %v", got, err)
			}
			if src == docURL && (!strings.HasPrefix(got.Text, "正文") || !strings.HasSuffix(got.Text, "结束")) {
				t.Error("embedded ordering changed")
			}
		})
	}
}

func TestSheetPagesAndHiddenTabs(t *testing.T) {
	var count atomic.Int32
	c := sheetServer(t, structure, func(a string) string {
		switch count.Add(1) {
		case 1:
			if a != "A1:H100" {
				t.Errorf("wrong first page %s", a)
			}
			return `{"ranges":[{"cells":[[{"value":"first"}]]}]}`
		case 2:
			if a != "A101:H120" {
				t.Errorf("wrong last page %s", a)
			}
			return "denied"
		default:
			t.Error("unexpected further call")
			return ""
		}
	})
	got, err := c.Read(t.Context(), identity, sheetURL)
	if err != nil || !got.Partial || count.Load() != 2 || !strings.Contains(got.Text, "first") || len(got.Items) != 2 || got.Items[0].Status != "denied" || !strings.Contains(got.Items[1].Detail, "A1:H100") {
		t.Errorf("%#v, %v", got, err)
	}
	if _, err := c.Read(t.Context(), identity, sheetURL+"?sheet=hidden"); err != denied {
		t.Errorf("hidden sheet returned %v", err)
	}
	if _, err := c.Read(t.Context(), identity, sheetURL+"?sheet=other"); err != missing {
		t.Errorf("missing sheet returned %v", err)
	}
}

func TestSheetRejectsMismatchedResponsesAndPreservesPartial(t *testing.T) {
	for i, tc := range []struct {
		output  string
		want    error
		partial bool
	}{
		{"denied", denied, false},
		{`{"ranges":[{"actual_range":"A1:C2","cells":[[{"value":"wrong"}]]}]}`, invalidResponse, false},
		{`{"ranges":[{"sheet_id":"other","cells":[[{"value":"wrong"}]]}]}`, invalidResponse, false},
		{`{"ranges":[{"cells":[[{},{},{}]]}]}`, invalidResponse, false},
		{`{"ranges":[]}`, invalidResponse, false},
		{`{"ranges":[{"truncated":true,"cells":[[{"value":"first"}]]}]}`, nil, true},
		{`{"has_more":true,"ranges":[{"cells":[]}]}`, nil, true},
		{`{"ranges":[{"cells":[[{"value":{"type":"image"}}]]}]}`, nil, true},
		{`{"ranges":[{"cells":[[{"value":"a|b"},{"value":false}]]}]}`, nil, false},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			c := sheetServer(t, structure, func(a string) string { return tc.output })
			got, err := c.Read(t.Context(), identity, sheetURL+"?sheet=tab&range=B1:C2")
			if err != tc.want || got.Partial != tc.partial || strings.Contains(got.Text, "wrong") {
				t.Errorf("unexpected sheet result %#v, %v", got, err)
			}
			if tc.want != nil {
				got, err = c.Read(t.Context(), identity, docURL)
				if err != nil || !got.Partial || !strings.Contains(got.Text, "正文") || strings.Contains(got.Text, "wrong") {
					t.Errorf("lost parent %#v, %v", got, err)
				}
			}
		})
	}
}
