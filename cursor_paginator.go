package celqueryengine

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"gorm.io/gen/field"
	"gorm.io/gorm"
)

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// SortDirection specifies the sort order for AIP-158 cursor-based keyset pagination.
type SortDirection string

const (
	SortAsc  SortDirection = "asc"
	SortDesc SortDirection = "desc"
)

// CursorOptions configures AIP-158 cursor parameters.
type CursorOptions struct {
	DefaultPageSize int
	MaxPageSize     int
	Direction       SortDirection // SortAsc or SortDesc (default: SortAsc)
}

// Cursor encapsulates protocol-agnostic AIP-158 keyset pagination state.
type Cursor[T any] struct {
	Limit      int
	NextCursor string
	HasMore    bool
	Direction  SortDirection
	MaxLimit   int
	GenField   field.Expr
}

// NewCursor creates a Google AIP-158 compliant cursor instance from request page_size and page_token.
func NewCursor[T any](pageSize int32, pageToken string, sortField field.Expr, opts ...CursorOptions) *Cursor[T] {
	defaultSize := DefaultPageSize
	maxSize := MaxPageSize
	dir := SortAsc

	if len(opts) > 0 {
		if opts[0].DefaultPageSize > 0 {
			defaultSize = opts[0].DefaultPageSize
		}
		if opts[0].MaxPageSize > 0 {
			maxSize = opts[0].MaxPageSize
		}
		if opts[0].Direction != "" {
			dir = opts[0].Direction
		}
	}

	limit := int(pageSize)
	if limit <= 0 {
		limit = defaultSize
	}
	if maxSize > 0 && limit > maxSize {
		limit = maxSize
	}

	return &Cursor[T]{
		Limit:      limit,
		NextCursor: pageToken,
		Direction:  dir,
		MaxLimit:   maxSize,
		GenField:   sortField,
	}
}

// Decode translates the opaque URL-safe Base64 token back into raw string text.
func (c *Cursor[T]) Decode() string {
	if c.NextCursor == "" {
		return ""
	}
	decoded, err := base64.RawURLEncoding.DecodeString(c.NextCursor)
	if err != nil {
		return ""
	}
	return string(decoded)
}

// Encode converts a raw cursor boundary value into an opaque URL-safe Base64 token.
func (c *Cursor[T]) Encode(rawValue string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(rawValue))
}

// NextPageToken returns the opaque token for the next page (AIP-158 accessor).
func (c *Cursor[T]) NextPageToken() string {
	return c.NextCursor
}

// PageSize returns the effective page size limit (AIP-158 accessor).
func (c *Cursor[T]) PageSize() int32 {
	return int32(c.Limit)
}

// Execute performs keyset-seek data fetching, Limit+1 lookahead detection, and slice trimming.
func (c *Cursor[T]) Execute(tx *gorm.DB, dest *[]T) error {
	dbColumnName := c.GenField.ColumnName().String()

	comparator := ">"
	orderDirection := "ASC"
	if c.Direction == SortDesc {
		comparator = "<"
		orderDirection = "DESC"
	}

	if lastValue := c.Decode(); lastValue != "" && dbColumnName != "" {
		tx = tx.Where(fmt.Sprintf("%s %s ?", dbColumnName, comparator), lastValue)
	}

	tx = tx.Order(fmt.Sprintf("%s %s", dbColumnName, orderDirection))

	err := tx.Limit(c.Limit + 1).Find(dest).Error
	if err != nil {
		return err
	}

	sliceVal := *dest
	sliceLen := len(sliceVal)

	if sliceLen > c.Limit {
		c.HasMore = true
		lastValidRow := sliceVal[c.Limit-1]

		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(lastValidRow); err != nil {
			return fmt.Errorf("paginator failed to parse model schema layout: %w", err)
		}

		gormField := stmt.Schema.LookUpField(dbColumnName)
		if gormField == nil {
			return fmt.Errorf("database column %s could not be mapped to a struct field", dbColumnName)
		}

		reflectVal := reflect.ValueOf(lastValidRow)
		if reflectVal.Kind() == reflect.Ptr {
			if reflectVal.IsNil() {
				return fmt.Errorf("unexpected nil element pointer located at lookahead boundary index")
			}
			reflectVal = reflectVal.Elem()
		}

		rawValue, isZero := gormField.ValueOf(tx.Statement.Context, reflectVal)
		if isZero && rawValue == nil {
			return fmt.Errorf("cursor value extracted from field %s is empty or uninitialized", gormField.Name)
		}

		var tokenStr string
		if t, ok := rawValue.(time.Time); ok {
			tokenStr = t.UTC().Format(time.RFC3339Nano)
		} else {
			tokenStr = fmt.Sprintf("%v", rawValue)
		}

		c.NextCursor = c.Encode(tokenStr)
		*dest = sliceVal[:c.Limit]
	} else {
		c.HasMore = false
		c.NextCursor = ""
	}

	return nil
}

// PageCursor represents a decoded AIP-158 pagination token supporting both offset and keyset/timestamp cursors.
type PageCursor struct {
	Offset            int    `json:"o,omitempty"`
	CursorID          string `json:"id,omitempty"`
	TimestampUnixNano int64  `json:"ts,omitempty"`
}

// EncodePageToken encodes an AIP-158 opaque URL-safe Base64 pagination token from an offset and cursor ID.
func EncodePageToken(offset int, cursorID string) string {
	payload, _ := json.Marshal(PageCursor{
		Offset:   offset,
		CursorID: cursorID,
	})
	return base64.RawURLEncoding.EncodeToString(payload)
}

// EncodeTimestampPageToken encodes a nanosecond-precision keyset cursor token (timestamp + tie-breaker cursorID).
func EncodeTimestampPageToken(ts time.Time, cursorID string) string {
	payload, _ := json.Marshal(PageCursor{
		CursorID:          cursorID,
		TimestampUnixNano: ts.UTC().UnixNano(),
	})
	return base64.RawURLEncoding.EncodeToString(payload)
}

// DecodePageToken decodes an AIP-158 Base64 page_token into a PageCursor.
// An empty token returns a zero-valued cursor (`Offset: 0, CursorID: ""`) without error.
func DecodePageToken(token string) (*PageCursor, error) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return &PageCursor{}, nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil {
		raw, err = base64.StdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid page_token encoding: %w", err)
		}
	}

	var cursor PageCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return nil, fmt.Errorf("invalid page_token payload: %w", err)
	}
	if cursor.Offset < 0 {
		return nil, fmt.Errorf("invalid negative offset in page_token")
	}
	return &cursor, nil
}

// PaginatedResult contains the fetched items and AIP-158 next_page_token.
type PaginatedResult[T any] struct {
	Items         []T
	NextPageToken string
	HasMore       bool
}

// ExecuteCursorPagination executes a paginated GORM query using AIP-158 keyset seek.
func ExecuteCursorPagination[T any](
	db *gorm.DB,
	pageSize int32,
	pageToken string,
	sortField field.Expr,
	direction SortDirection,
) (PaginatedResult[T], error) {
	cursor := NewCursor[T](
		pageSize,
		pageToken,
		sortField,
		CursorOptions{
			DefaultPageSize: DefaultPageSize,
			MaxPageSize:     MaxPageSize,
			Direction:       direction,
		},
	)

	var items []T
	err := cursor.Execute(db, &items)
	if err != nil {
		return PaginatedResult[T]{}, err
	}

	return PaginatedResult[T]{
		Items:         items,
		NextPageToken: cursor.NextPageToken(),
		HasMore:       cursor.HasMore,
	}, nil
}
