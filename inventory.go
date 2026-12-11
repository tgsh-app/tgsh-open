// Package inventory reads and compares inventory v1 observations.
package inventory

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	Complete     = "complete"
	Partial      = "partial"
	Limit        = "limit"
	ReadError    = "read_error"
	NotStarted   = "not_started"
	Inconsistent = "inconsistent"
)

type Key struct {
	PeerType string `json:"peer_type"`
	PeerID   string `json:"peer_id"`
}

type Dialog struct {
	Key
	Kind      string       `json:"kind"`
	Title     *string      `json:"title,omitempty"`
	Username  *string      `json:"username,omitempty"`
	Unread    *json.Number `json:"unread,omitempty"`
	Pinned    *bool        `json:"pinned,omitempty"`
	Muted     *bool        `json:"muted,omitempty"`
	Forbidden *bool        `json:"forbidden,omitempty"`
}

type Folder struct {
	Status  string      `json:"status"`
	Reason  string      `json:"reason,omitempty"`
	Count   json.Number `json:"count"`
	Dialogs []Dialog    `json:"dialogs"`
}

type Folders struct {
	Main    Folder `json:"main"`
	Archive Folder `json:"archive"`
}

type Observation struct {
	Format      string      `json:"format"`
	Version     json.Number `json:"version"`
	Source      string      `json:"source"`
	OwnerUserID string      `json:"owner_user_id"`
	StartedAt   string      `json:"started_at"`
	FinishedAt  string      `json:"finished_at"`
	Folders     Folders     `json:"folders"`
}

//go:embed docs/contracts/inventory-v1/schema.json
var schemaJSON []byte

var contract = sync.OnceValues(func() (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
	if err != nil {
		return nil, err
	}
	const schemaURL = "urn:inventory:v1"
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(schemaURL, doc); err != nil {
		return nil, err
	}
	return c.Compile(schemaURL)
})

func ValidID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

func ValidUsername(name string) bool {
	return name != "" && strings.IndexFunc(name, func(r rune) bool {
		// JSON Schema patterns use ECMAScript whitespace, including BOM.
		return r == '@' || (unicode.IsSpace(r) && r != '\u0085') || r == '\uFEFF'
	}) == -1
}

func ReadFile(path string) (*Observation, error) {
	o, _, err := readFile(path)
	return o, err
}

// ReadFileWithDigest returns a validated observation and the SHA-256 of the
// same bytes that were parsed.
func ReadFileWithDigest(path string) (*Observation, [sha256.Size]byte, error) {
	o, data, err := readFile(path)
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	return o, sha256.Sum256(data), nil
}

func readFile(path string) (*Observation, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	observation, err := Parse(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return observation, data, nil
}

func Parse(data []byte) (*Observation, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("inventory must be UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	doc, err := decodeValue(decoder, 0)
	if err != nil {
		return nil, fmt.Errorf("decode inventory: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after inventory object")
	}
	schema, err := contract()
	if err != nil {
		return nil, fmt.Errorf("load inventory schema: %w", err)
	}
	if err := schema.Validate(doc); err != nil {
		return nil, err
	}
	var o Observation
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, err
	}
	if err := o.validate(); err != nil {
		return nil, err
	}
	return &o, nil
}

// decodeValue preserves exact numbers for schema validation and rejects repeated
// object members before decoding the validated document into structs.
func decodeValue(d *json.Decoder, depth int) (any, error) {
	if depth > 8 {
		return nil, errors.New("unexpected nesting in inventory")
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := map[string]any{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name := key.(string) // Decoder.Token requires a string object key.
			if _, duplicate := object[name]; duplicate {
				return nil, fmt.Errorf("duplicate object member %q", name)
			}
			value, err := decodeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			object[name] = value
		}
		_, err := d.Token()
		return object, err
	case json.Delim('['):
		array := []any{}
		for d.More() {
			value, err := decodeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		_, err := d.Token()
		return array, err
	default:
		return token, nil
	}
}

func (o *Observation) validate() error {
	if !ValidID(o.OwnerUserID) {
		return errors.New("owner_user_id is outside the inventory ID range")
	}
	if instantSortKey(o.FinishedAt) < instantSortKey(o.StartedAt) {
		return errors.New("finished_at precedes started_at")
	}
	mainKeys, err := validateFolder(o.Folders.Main)
	if err != nil {
		return fmt.Errorf("main: %w", err)
	}
	archiveKeys, err := validateFolder(o.Folders.Archive)
	if err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	if o.Folders.Main.Status == Complete && o.Folders.Archive.Status == Complete {
		for key := range archiveKeys {
			if _, found := mainKeys[key]; found {
				return fmt.Errorf("both complete folders contain %s:%s", key.PeerType, key.PeerID)
			}
		}
	}
	return nil
}

// FinishedAtSortKey returns a lexical UTC sort key for a validated observation.
// Equivalent timestamps have the same key regardless of fractional precision.
func (o *Observation) FinishedAtSortKey() string {
	return instantSortKey(o.FinishedAt)
}

// The schema has checked the calendar and fixed UTC layout. Removing Z and
// insignificant fractional zeros makes lexical order equal chronological order.
func instantSortKey(instant string) string {
	const wholeSeconds = len("2006-01-02T15:04:05")
	fraction := instant[wholeSeconds : len(instant)-1]
	return instant[:wholeSeconds] + strings.TrimRight(fraction, "0.")
}

func validateFolder(folder Folder) (map[Key]struct{}, error) {
	count, _ := new(big.Rat).SetString(folder.Count.String()) // checked by the schema
	if count.Cmp(big.NewRat(int64(len(folder.Dialogs)), 1)) != 0 {
		return nil, errors.New("count differs from the number of dialogs")
	}
	keys := make(map[Key]struct{}, len(folder.Dialogs))
	for _, row := range folder.Dialogs {
		if !ValidID(row.PeerID) {
			return nil, errors.New("peer_id is outside the inventory ID range")
		}
		if row.Username != nil && !ValidUsername(*row.Username) {
			return nil, errors.New("invalid username")
		}
		if _, found := keys[row.Key]; found {
			return nil, fmt.Errorf("duplicate dialog %s:%s", row.PeerType, row.PeerID)
		}
		keys[row.Key] = struct{}{}
	}
	return keys, nil
}

func WriteJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}
