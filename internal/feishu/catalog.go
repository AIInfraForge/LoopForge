package feishu

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// CatalogPage contains exactly one page of spaces or immediate Wiki children.
type CatalogPage struct {
	Items []CatalogItem `json:"items"`
	Next  string        `json:"next"`
}

type CatalogItem struct {
	ID       string `json:"id"` // space_id for spaces, node_token for every child
	Title    string `json:"title"`
	Type     string `json:"type"`
	HasChild bool   `json:"hasChild"`
}

const (
	catalogPageSize         = 50
	badCatalog      failure = "知识空间、父节点或分页参数无效，请重新打开目录。"
)

var (
	// The my_library alias is only valid for user tokens.
	spaceNumber = regexp.MustCompile(`^[0-9]{1,32}$`)
	pageCursor  = regexp.MustCompile(`^[A-Za-z0-9_+/=-]{1,512}$`)
)

// Catalog uses the current app's access only. It never follows a returned URL,
// recurses into a child or automatically requests the next page.
func (c *Client) Catalog(ctx context.Context, token, spaceID, parent, cursor string) (CatalogPage, error) {
	endpoint := "wiki/v2/spaces"
	q := url.Values{"page_size": {strconv.Itoa(catalogPageSize)}}
	if spaceID != "" {
		if !spaceNumber.MatchString(spaceID) {
			return CatalogPage{}, badCatalog
		}
		endpoint = path.Join(endpoint, spaceID, "nodes")
	}
	if parent != "" {
		if spaceID == "" || !resourceID.MatchString(parent) {
			return CatalogPage{}, badCatalog
		}
		q.Set("parent_node_token", parent)
	}
	if cursor != "" {
		if !pageCursor.MatchString(cursor) {
			return CatalogPage{}, badCatalog
		}
		q.Set("page_token", cursor)
	}
	var data struct {
		Items []struct {
			SpaceID  string `json:"space_id"`
			Name     string `json:"name"`
			Title    string `json:"title"`
			Node     string `json:"node_token"`
			Parent   string `json:"parent_node_token"`
			Object   string `json:"obj_type"`
			HasChild bool   `json:"has_child"`
		} `json:"items"`
		More bool   `json:"has_more"`
		Next string `json:"page_token"`
	}
	if err := c.api(ctx, token, endpoint+"?"+q.Encode(), nil, &data); err != nil {
		return CatalogPage{}, err
	}
	if len(data.Items) > catalogPageSize {
		return CatalogPage{}, invalidResponse
	}
	page := CatalogPage{Items: make([]CatalogItem, 0, len(data.Items))}
	if data.More {
		if data.Next == cursor || !pageCursor.MatchString(data.Next) {
			return CatalogPage{}, invalidResponse
		}
		page.Next = data.Next
	}
	for _, raw := range data.Items {
		item := CatalogItem{ID: raw.Node, Title: raw.Title, Type: raw.Object, HasChild: raw.HasChild}
		if spaceID == "" {
			if !spaceNumber.MatchString(raw.SpaceID) {
				return CatalogPage{}, invalidResponse
			}
			item = CatalogItem{ID: raw.SpaceID, Title: raw.Name, Type: "space", HasChild: true}
		} else {
			if !resourceID.MatchString(raw.Node) || !resourceID.MatchString(raw.Object) || raw.Object == "space" ||
				raw.SpaceID != "" && raw.SpaceID != spaceID || parent != "" && raw.Parent != "" && raw.Parent != parent {
				return CatalogPage{}, invalidResponse
			}
		}
		item.Title = clip(strings.TrimSpace(item.Title), 512)
		if item.Title == "" {
			item.Title = "未命名"
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
