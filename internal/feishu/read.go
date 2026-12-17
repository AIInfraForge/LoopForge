package feishu

import (
	"context"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Result struct {
	Title   string `json:"title"`
	Text    string `json:"text"`
	Items   []Item `json:"items"`
	Partial bool   `json:"partial"`
}

type Item struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Token  string `json:"-"` // only for authorized media, never a bearer credential
}

// One budget spans the document, its embedded resources and all sheet pages.
const (
	maxText    = 128 << 10
	maxItems   = 64
	maxLookups = 20
)

type reading struct {
	client  *Client
	ctx     context.Context
	token   string
	result  Result
	text    strings.Builder
	lookups int
	clipped bool
	limited bool
}

// Preserve already read text on rate limits, but do not keep making requests
// for each subsequent image or worksheet after Feishu has asked us to stop.
func (r *reading) lookup(call func() error) error {
	if r.limited {
		return throttled
	}
	if r.lookups >= maxLookups {
		return tooLarge
	}
	r.lookups++
	err := call()
	r.limited = err == throttled
	return err
}

func clip(s string, size int) string {
	if len(s) <= size {
		return s
	}
	for size > 0 && !utf8.RuneStart(s[size]) {
		size--
	}
	return s[:size]
}

func (r *reading) write(s string) {
	if r.clipped {
		return
	}
	if remaining := maxText - r.text.Len(); len(s) > remaining {
		s = clip(s, remaining)
		r.clipped = true
		r.result.Partial = true
	}
	r.text.WriteString(s)
}

func (r *reading) add(it Item) {
	it.Name = clip(it.Name, 256)
	if it.Status != "available" {
		r.result.Partial = true
	}
	r.result.Items = append(r.result.Items, it)
}

func failedItem(kind, name string, err error) Item {
	status := "failed"
	if err == denied || err == exportDenied || err == missing {
		status = "denied"
	}
	return Item{Kind: kind, Name: name, Status: status, Detail: PublicError(err)}
}

// Read parses only requested document types. A Wiki token is never retried as
// a Docx or Sheet token when lookup fails.
func (c *Client) Read(ctx context.Context, token, rawURL string) (Result, error) {
	ref, err := parseLink(rawURL)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	r := reading{client: c, ctx: ctx, token: token, result: Result{Items: []Item{}}}
	if ref.kind == "wiki" {
		var info struct {
			Node struct {
				Title     string
				NodeToken string `json:"node_token"`
				Object    string `json:"obj_type"`
				Token     string `json:"obj_token"`
			}
		}
		if err := c.api(ctx, token, "wiki/v2/spaces/get_node?token="+ref.id, nil, &info); err != nil {
			return Result{}, err
		}
		n := info.Node
		if !resourceID.MatchString(n.Token) || (n.NodeToken != "" && n.NodeToken != ref.id) {
			return Result{}, invalidResponse
		}
		r.result.Title = clip(n.Title, 512)
		ref.kind, ref.id = n.Object, n.Token
	}
	switch ref.kind {
	case "docx":
		if ref.sheet != "" {
			return Result{}, badLink
		}
		err = r.document(ref.id)
	case "sheet", "sheets":
		err = r.workbook(ref)
	default:
		err = unsupported
	}
	if err != nil {
		return Result{}, err
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	r.result.Text = strings.TrimSpace(r.text.String())
	if r.clipped {
		r.add(failedItem("notice", "剩余内容未读取", tooLarge))
	}
	return r.result, nil
}

type completeness struct {
	More      bool `json:"has_more"`
	Truncated bool `json:"truncated"`
	Clipped   bool `json:"is_truncated"`
}

func (c completeness) incomplete() bool { return c.More || c.Clipped || c.Truncated }

func (r *reading) document(id string) error {
	var data struct {
		completeness
		Document struct {
			completeness
			ID      string `json:"document_id"`
			Title   string
			Content string
			Tips    string
		}
	}
	body := map[string]any{
		"format":        "xml",
		"export_option": map[string]bool{"export_block_id": true, "export_style_attrs": true, "export_cite_extra_data": true},
	}
	if err := r.client.api(r.ctx, r.token, "docs_ai/v1/documents/"+id+"/fetch", body, &data); err != nil {
		return err
	}
	doc := data.Document
	if doc.Content == "" || doc.ID != "" && doc.ID != id {
		return invalidResponse
	}
	if doc.Title != "" {
		r.result.Title = clip(doc.Title, 512)
	}
	if doc.incomplete() || data.incomplete() || doc.Tips != "" {
		r.add(failedItem("notice", "正文可能未完整返回", invalidResponse))
	}
	return r.renderXML(doc.Content)
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// Read only actual XML elements. Text, external URLs, comments and HTML
// placeholders never generate requests or grant access to an attachment.
func (r *reading) renderXML(content string) error {
	d := xml.NewDecoder(strings.NewReader(content))
	d.Entity = map[string]string{"nbsp": "\u00a0"}
	var title strings.Builder
	var depth, cellDepth int
	var lists []int
	var inTitle, inPre, seen bool
	for {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		tok, err := d.Token()
		if err == io.EOF && seen {
			break
		}
		if err != nil {
			return invalidResponse
		}
		if r.clipped || len(r.result.Items) >= maxItems {
			r.clipped = true
			break
		}
		switch t := tok.(type) {
		case xml.Directive:
			return invalidResponse
		case xml.CharData:
			s := string(t)
			if inTitle {
				title.WriteString(clip(s, 512-title.Len()))
			} else if cellDepth > 0 {
				r.write(cellText(s))
			} else if inPre || strings.TrimSpace(s) != "" || !strings.ContainsAny(s, "\r\n") {
				r.write(s)
			}
		case xml.StartElement:
			depth++
			if depth > 96 {
				return invalidResponse
			}
			seen = true
			name := t.Name.Local
			if t.Name.Space != "" {
				name = "unsupported"
			}
			switch name {
			case "title":
				inTitle = true
			case "p", "div", "blockquote":
				if cellDepth == 0 && !inTitle && r.text.Len() > 0 && !strings.HasSuffix(r.text.String(), "\n") {
					r.write("\n")
				}
			case "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9":
				r.write("\n" + strings.Repeat("#", int(name[1]-'0')) + " ")
			case "br", "hr":
				if cellDepth > 0 {
					r.write(" ")
				} else {
					r.write("\n")
				}
			case "ol":
				lists = append(lists, 1)
			case "ul":
				lists = append(lists, 0)
			case "li":
				prefix := "- "
				if i := len(lists) - 1; i >= 0 {
					if lists[i] > 0 {
						prefix = strconv.Itoa(lists[i]) + ". "
						lists[i]++
					}
					prefix = strings.Repeat("  ", i) + prefix
				}
				r.write("\n" + prefix)
			case "checkbox":
				if attr(t, "done") == "true" {
					r.write("\n[x] ")
				} else {
					r.write("\n[ ] ")
				}
			case "pre":
				inPre = true
				r.write("\n```\n")
			case "table":
				r.add(Item{Kind: "table", Name: "文档内表格", Status: "available", Detail: "已读取表格单元格"})
				r.write("\n")
			case "tr":
				r.write("| ")
			case "td", "th":
				cellDepth++
				for _, k := range []string{"rowspan", "colspan"} {
					if n, err := strconv.Atoi(attr(t, k)); err == nil && n > 1 {
						r.write("[" + k + "=" + strconv.Itoa(n) + "] ")
					}
				}
			case "fragment", "excerpt":
				r.result.Partial = true
			case "img", "source", "sheet":
				if inTitle || inPre {
					return invalidResponse
				}
				if err := r.embedded(t); err != nil {
					return err
				}
			case "cite":
				// A citation links to another resource. It is not an embedded region.
				if attr(t, "file-type") == "sheets" {
					r.add(failedItem("table", "引用的电子表格未指定区域", unsupported))
				}
			case "doc", "document", "body", "b", "strong", "i", "em", "del", "u", "s", "a", "span", "code", "latex", "figure", "caption", "thead", "tbody", "tfoot", "colgroup", "col", "grid", "column", "callout", "sup", "sub":
				// Layout and rich text are preserved through their children.
			default:
				r.add(failedItem("block", "未支持的内容块", unsupported))
				r.write("[未读取的内容块]")
				if d.Skip() != nil {
					return invalidResponse
				}
				depth--
			}
		case xml.EndElement:
			depth--
			switch t.Name.Local {
			case "title":
				inTitle = false
				if v := strings.TrimSpace(title.String()); v != "" {
					r.result.Title = v
				}
			case "ol", "ul":
				lists = lists[:len(lists)-1]
			case "pre":
				inPre = false
				r.write("\n```\n")
			case "th", "td":
				cellDepth--
				r.write(" | ")
			case "p", "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9", "tr", "blockquote":
				if cellDepth == 0 {
					r.write("\n")
				}
			}
		}
	}
	return nil
}

func (r *reading) embedded(e xml.StartElement) error {
	id := attr(e, "token")
	if e.Name.Local == "sheet" {
		sheet, area := attr(e, "sheet-id"), attr(e, "range")
		bounds, ok := parseRange(area)
		if !ok || !resourceID.MatchString(sheet) || !resourceID.MatchString(id) {
			r.add(Item{Kind: "table", Name: "内嵌电子表格", Status: "failed", Detail: "未提供可核验的工作表和单元格范围，未读取。"})
			r.write("[未读取的内嵌电子表格]")
			return nil
		}
		err := r.sheet(id, sheet, "内嵌电子表格", bounds)
		if err == expired {
			return err
		}
		if err != nil {
			r.add(failedItem("table", "内嵌电子表格", err))
			r.write("[未读取的内嵌电子表格]")
		}
		return nil
	}
	kind, label := "image", "图片"
	if e.Name.Local == "source" {
		kind, label = "attachment", "附件"
	}
	name := clip(strings.TrimSpace(attr(e, "name")), 256)
	if name == "" {
		name = label
	}
	r.write("[" + name + "]")
	var err error
	switch {
	case !resourceID.MatchString(id) || attr(e, "url") != "" || attr(e, "href") != "":
		err = unsupported
	default:
		err = r.lookup(func() error { return r.client.checkExport(r.ctx, r.token, id) })
	}
	if err == expired {
		return err
	}
	if err != nil {
		r.add(failedItem(kind, name, err))
	} else {
		r.add(Item{Kind: kind, Name: name, Status: "available", Detail: "已通过导出检查，尚未下载或解析。", Token: id})
	}
	return nil
}
