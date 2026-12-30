package celqueryengine

import (
	"fmt"
	"strings"

	gormeval "github.com/e-component/cel-queryengine/evaluators/gorm"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"gorm.io/gorm"
)

// ApplyFieldMask projects only the requested columns in GORM based on a protobuf FieldMask (AIP-157).
// Every projected column is strictly validated as a safe SQL identifier (`col` or `table.col`) to prevent SQL injection.
// Optional `mandatoryColumns` (such as primary or cursor keys like `"OrderID"` or `"id"`) are always preserved in the projection.
func ApplyFieldMask(db *gorm.DB, mask *fieldmaskpb.FieldMask, fieldMap map[string]string, mandatoryColumns ...string) *gorm.DB {
	if db == nil || mask == nil || len(mask.GetPaths()) == 0 {
		return db
	}

	seen := make(map[string]struct{}, len(mask.GetPaths())+len(mandatoryColumns))
	selectedColumns := make([]string, 0, len(mask.GetPaths())+len(mandatoryColumns))

	addCol := func(raw string) {
		clean, ok := gormeval.SanitizeSQLIdentifier(raw)
		if !ok {
			return
		}
		if _, exists := seen[clean]; !exists {
			seen[clean] = struct{}{}
			selectedColumns = append(selectedColumns, clean)
		}
	}

	for _, path := range mask.GetPaths() {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if path == "*" {
			return db
		}

		var colName string
		if fieldMap != nil {
			if mapped, ok := fieldMap[path]; ok {
				colName = mapped
			} else if mapped, ok := fieldMap[ToSnakeCase(path)]; ok {
				colName = mapped
			} else {
				colName = ToSnakeCase(path)
			}
		} else {
			colName = ToSnakeCase(path)
		}

		addCol(colName)
	}

	if len(selectedColumns) == 0 {
		return db
	}

	for _, mCol := range mandatoryColumns {
		addCol(mCol)
	}

	return db.Select(selectedColumns)
}

// ApplyFieldMaskStrict projects only columns explicitly allowed in allowedFieldMap (plus mandatoryColumns),
// returning an error if any requested FieldMask path is unmapped or unsafe.
func ApplyFieldMaskStrict(db *gorm.DB, mask *fieldmaskpb.FieldMask, allowedFieldMap map[string]string, mandatoryColumns ...string) (*gorm.DB, error) {
	if db == nil || mask == nil || len(mask.GetPaths()) == 0 {
		return db, nil
	}

	seen := make(map[string]struct{}, len(mask.GetPaths())+len(mandatoryColumns))
	selectedColumns := make([]string, 0, len(mask.GetPaths())+len(mandatoryColumns))

	for _, path := range mask.GetPaths() {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if path == "*" {
			return db, nil
		}
		mapped, ok := allowedFieldMap[path]
		if !ok {
			mapped, ok = allowedFieldMap[ToSnakeCase(path)]
		}
		if !ok {
			return db, fmt.Errorf("field mask path %q is not in allowed field map", path)
		}
		clean, valid := gormeval.SanitizeSQLIdentifier(mapped)
		if !valid {
			return db, fmt.Errorf("mapped column %q for field %q is not a valid SQL identifier", mapped, path)
		}
		if _, exists := seen[clean]; !exists {
			seen[clean] = struct{}{}
			selectedColumns = append(selectedColumns, clean)
		}
	}

	for _, mCol := range mandatoryColumns {
		clean, valid := gormeval.SanitizeSQLIdentifier(mCol)
		if !valid {
			return db, fmt.Errorf("mandatory column %q is not a valid SQL identifier", mCol)
		}
		if _, exists := seen[clean]; !exists {
			seen[clean] = struct{}{}
			selectedColumns = append(selectedColumns, clean)
		}
	}

	if len(selectedColumns) > 0 {
		return db.Select(selectedColumns), nil
	}
	return db, nil
}
