package main

import (
	"encoding/json"
	"errors"
	"net/url"
)

type rowTable struct{ ID, Name string }

func rowTables(config json.RawMessage) []rowTable {
	var data struct{ Tables []rowTable }
	if json.Unmarshal(config, &data) != nil {
		return nil
	}
	tables := data.Tables[:0]
	for _, table := range data.Tables {
		if table.ID != "" && table.Name != "" {
			tables = append(tables, table)
		}
	}
	return tables
}

type rowPage struct {
	Rows []map[string]json.RawMessage `json:"rows"`
	Next json.RawMessage              `json:"next"`
}

func decodeRows(text string) (rowPage, error) {
	var page rowPage
	bad := errors.New("Invalid table response.")
	if json.Unmarshal([]byte(text), &page) != nil || page.Rows == nil {
		return rowPage{}, bad
	}
	for _, row := range page.Rows {
		if row == nil {
			return rowPage{}, bad
		}
	}
	if page.Next != nil {
		switch page.Next[0] {
		case '[', '{', 'n':
			return rowPage{}, bad
		}
	}
	return page, nil
}

func cellText(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func rowsURL(env, block, table string, after json.RawMessage) string {
	q := url.Values{"env": {env}, "block": {block}, "table": {table}}
	if after != nil {
		q.Set("after", cellText(after))
	}
	return "/api/rows?" + q.Encode()
}
