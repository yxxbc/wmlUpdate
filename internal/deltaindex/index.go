// Package deltaindex describes signed optional metadata separate from the v1 update manifest.
package deltaindex

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"path"
	"strings"

	"github.com/yxxbc/wmlUpdate/internal/version"
)

const MaxBytes = 128 << 10

type Index struct {
	SchemaVersion int     `json:"schema_version"`
	AppID         string  `json:"app_id"`
	Channel       string  `json:"channel"`
	Version       string  `json:"version"`
	Entries       []Entry `json:"entries"`
}

type Entry struct {
	From         string `json:"from"`
	BaseName     string `json:"base_name"`
	BaseSHA256   string `json:"base_sha256"`
	TargetSHA256 string `json:"target_sha256"`
	URL          string `json:"url"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
	Format       string `json:"format"`
}

func Parse(data []byte) (*Index, error) {
	if len(data) > MaxBytes {
		return nil, errors.New("delta index exceeds size limit")
	}
	var idx Index
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&idx); err != nil {
		return nil, err
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return nil, errors.New("trailing data in delta index")
	}
	to, err := version.Parse(idx.Version)
	if err != nil || idx.SchemaVersion != 1 || idx.AppID == "" || idx.Channel == "" || len(idx.Entries) > 64 {
		return nil, errors.New("invalid delta index")
	}
	for _, e := range idx.Entries {
		from, err := version.Parse(e.From)
		if err != nil || from.Compare(to) >= 0 || !e.Valid() {
			return nil, errors.New("invalid delta index entry")
		}
	}
	return &idx, nil
}

func (e Entry) Valid() bool {
	u, err := url.Parse(e.URL)
	return err == nil && u.User == nil && u.Fragment == "" && e.URL != "" &&
		e.BaseName == path.Base(e.BaseName) && e.BaseName != "." && e.BaseName != ".." &&
		!strings.ContainsAny(e.BaseName, "\\:") && len(e.BaseName) <= 240 &&
		digest(e.BaseSHA256) && digest(e.TargetSHA256) && digest(e.SHA256) &&
		e.Size > 0 && e.Format != ""
}

func digest(v string) bool {
	_, err := hex.DecodeString(v)
	return len(v) == 64 && err == nil
}
