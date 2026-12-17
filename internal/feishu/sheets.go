package feishu

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Sheet AI accepts A1 ranges independently of the sheet selector. Never send
// an unchecked range, union, formula, workbook name or sheet name.
type area struct{ x1, y1, x2, y2 int }

var a1 = regexp.MustCompile(`^([A-Z]{1,3})([1-9][0-9]{0,6})(:([A-Z]{1,3})([1-9][0-9]{0,6}))?$`)

func columnIndex(s string) int {
	n := 0
	for _, ch := range s {
		n = n*26 + int(ch-'A') + 1
	}
	return n
}

func columnName(n int) string {
	s := ""
	for n > 0 {
		n--
		s = string(rune('A'+n%26)) + s
		n /= 26
	}
	return s
}

func parseRange(s string) (area, bool) {
	m := a1.FindStringSubmatch(strings.ToUpper(s))
	if m == nil {
		return area{}, false
	}
	if m[3] == "" {
		m[4], m[5] = m[1], m[2]
	}
	y1, _ := strconv.Atoi(m[2])
	y2, _ := strconv.Atoi(m[5])
	b := area{columnIndex(m[1]), y1, columnIndex(m[4]), y2}
	return b, b.x1 <= b.x2 && b.y1 <= b.y2 && b.x2 <= 16384 && b.y2 <= 1048576
}

func (a area) String() string {
	return columnName(a.x1) + strconv.Itoa(a.y1) + ":" + columnName(a.x2) + strconv.Itoa(a.y2)
}

func (a area) contains(b area) bool {
	return a.x1 <= b.x1 && a.y1 <= b.y1 && b.x2 <= a.x2 && b.y2 <= a.y2
}

// Both the input and the output are serialized JSON strings in the official
// sheet_ai envelope. This client exposes no general tool dispatcher.
func (r *reading) sheetQuery(id, tool string, input map[string]any, out any) error {
	input["excel_id"] = id
	encoded, err := json.Marshal(input)
	if err != nil {
		return invalidResponse
	}
	var data struct{ Output string }
	body := map[string]string{"tool_name": tool, "input": string(encoded)}
	err = r.lookup(func() error {
		return r.client.api(r.ctx, r.token, "sheet_ai/v2/spreadsheets/"+id+"/tools/invoke_read", body, &data)
	})
	if err != nil {
		return err
	}
	if json.Unmarshal([]byte(data.Output), out) != nil {
		return invalidResponse
	}
	return nil
}

type sheetMeta struct {
	ID        string `json:"sheet_id"`
	Name      string `json:"sheet_name"`
	Title     string
	Rows      int `json:"row_count"`
	Cols      int `json:"column_count"`
	Hidden    bool
	Protected bool
}

func (r *reading) workbook(ref link) error {
	var book struct {
		completeness
		Title  string
		Sheets []sheetMeta
	}
	if err := r.sheetQuery(ref.id, "get_workbook_structure", map[string]any{}, &book); err != nil {
		return err
	}
	if len(book.Sheets) == 0 {
		return missing
	}
	if book.Title != "" {
		r.result.Title = clip(book.Title, 512)
	}
	if book.incomplete() {
		r.add(failedItem("notice", "工作簿未完整返回", invalidResponse))
	}
	loaded := false
	var lastErr error = missing
	for _, s := range book.Sheets {
		if ref.sheet != "" && s.ID != ref.sheet {
			continue
		}
		if r.limited {
			r.add(failedItem("notice", "剩余工作表未读取", throttled))
			break
		}
		if r.clipped || len(r.result.Items) >= maxItems || r.lookups >= maxLookups {
			r.clipped = true
			break
		}
		name := clip(s.Name, 256)
		if name == "" {
			name = clip(s.Title, 256)
		}
		if name == "" {
			name = "电子表格"
		}
		var err error
		switch {
		case !resourceID.MatchString(s.ID):
			err = invalidResponse
		case s.Hidden || s.Protected:
			r.add(Item{Kind: "table", Name: name, Status: "denied", Detail: "工作表已隐藏或受保护，未读取。"})
			lastErr = denied
			continue
		default:
			bounds := area{1, 1, s.Cols, s.Rows}
			if ref.area != "" {
				bounds, _ = parseRange(ref.area)
			}
			if bounds.x2 < 1 || bounds.y2 < 1 || bounds.x2 > 16384 || bounds.y2 > 1048576 {
				err = invalidResponse
			} else {
				err = r.sheet(ref.id, s.ID, name, bounds)
			}
		}
		if err == expired {
			return err
		}
		if err != nil {
			lastErr = err
			r.add(failedItem("table", name, err))
		} else {
			loaded = true
		}
		if ref.sheet != "" {
			break
		}
	}
	if !loaded {
		return lastErr
	}
	return nil
}

type sheetCells struct {
	completeness
	SheetID string `json:"sheet_id"`
	Range   string
	Actual  string `json:"actual_range"`
	Cells   [][]struct {
		Value json.RawMessage
	}
}

// Keep the exact starting cell and chunk rows within the requested rectangle.
// A resource limit never causes a second, wider request.
func (r *reading) sheet(book, id, name string, bounds area) error {
	const pageRows = 100
	const maxCols = 64
	lastCol := min(bounds.x2, bounds.x1+maxCols-1)
	partial := lastCol < bounds.x2
	lastRow := bounds.y1 - 1
	var reason error
	for start := bounds.y1; start <= bounds.y2; start += pageRows {
		if r.clipped {
			partial = true
			break
		}
		page := area{bounds.x1, start, lastCol, min(start+pageRows-1, bounds.y2)}
		var out struct {
			completeness
			Ranges []sheetCells
		}
		err := r.sheetQuery(book, "get_cell_ranges", map[string]any{
			"sheet_id": id, "ranges": []string{page.String()}, "value_render_option": "raw_value",
			"cell_limit": pageRows * maxCols, "max_chars": maxText,
		}, &out)
		if err == nil && len(out.Ranges) != 1 {
			err = invalidResponse
		}
		if err == nil {
			cells := out.Ranges[0]
			if !cells.matches(id, page) {
				err = invalidResponse
			} else {
				r.write("\n" + name + " · " + page.String() + "\n")
				if !r.writeGrid(cells) || out.incomplete() || cells.incomplete() {
					partial = true
					break
				}
				lastRow = page.y2
			}
		}
		if err != nil {
			if start == bounds.y1 || err == expired {
				return err
			}
			partial = true
			reason = err
			break
		}
	}
	it := Item{Kind: "table", Name: name, Status: "available", Detail: "已读取 " + bounds.String()}
	if partial {
		it.Status = "failed"
		it.Detail = "工作表未完整返回"
		if lastRow >= bounds.y1 {
			it.Detail = "已读取 " + (area{bounds.x1, bounds.y1, lastCol, lastRow}).String() + "，其余内容未读取"
		}
		if reason != nil {
			it.Detail += "。" + PublicError(reason)
		}
	}
	r.add(it)
	return nil
}

func (s sheetCells) matches(id string, page area) bool {
	if (s.SheetID != "" && s.SheetID != id) || s.Cells == nil || len(s.Cells) > page.y2-page.y1+1 {
		return false
	}
	for _, value := range []string{s.Range, s.Actual} {
		if value == "" {
			continue
		}
		if a, ok := parseRange(value); !ok || !page.contains(a) {
			return false
		}
	}
	for _, row := range s.Cells {
		if len(row) > page.x2-page.x1+1 {
			return false
		}
	}
	return true
}

func cellText(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.ReplaceAll(s, "|", "\\|")
}

func (r *reading) writeGrid(grid sheetCells) bool {
	complete := true
	for _, row := range grid.Cells {
		var fields []string
		for _, cell := range row {
			value := string(cell.Value)
			switch {
			case value == "" || value == "null":
				value = ""
			case value[0] == '"':
				if json.Unmarshal(cell.Value, &value) != nil {
					complete = false
					value = ""
				}
			case value[0] == '[' || value[0] == '{':
				complete = false
				value = "[未解析的单元格]"
			}
			fields = append(fields, cellText(value))
		}
		r.write("| " + strings.Join(fields, " | ") + " |\n")
		if r.clipped {
			return false
		}
	}
	return complete
}
