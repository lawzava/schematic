package runtime

import (
	"net/http"
	"net/url"
)

// ServeEditorRows is for the trusted editor listener only. It reads one page
// from an applied data table, independently of visitor access policies.
func (d *DataAPI) ServeEditorRows(w http.ResponseWriter, r *http.Request, block, table string, after *string) {
	w.Header().Set("Cache-Control", "no-store")
	leave := d.admit(w, r)
	if leave == nil {
		return
	}
	defer leave()
	var match *tableInfo
	for _, t := range d.state.Load().tables {
		if t.Data == block && t.ID == table {
			if match != nil {
				writeJSON(w, 409, map[string]string{"error": "ambiguous table"})
				return
			}
			match = t
		}
	}
	if match == nil {
		writeJSON(w, 404, map[string]string{"error": "table not found"})
		return
	}
	params := url.Values{}
	if after != nil {
		params.Set("after", *after)
	}
	db, err := d.open(d.env)
	if err == nil {
		q := query{ctx: r.Context(), db: db, t: match}
		status, body, err := q.listParams(params)
		if err == nil {
			writeJSON(w, status, body)
			return
		}
		if ae, ok := err.(*apiError); ok && ae.status == 400 {
			writeJSON(w, 400, map[string]string{"error": "invalid row cursor"})
			return
		}
	}
	writeJSON(w, 500, map[string]string{"error": "cannot read rows"})
}
