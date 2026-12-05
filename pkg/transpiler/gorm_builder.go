package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

type structAssocInfo struct {
	FieldName     string
	TargetType    types.Type
	TargetStruct  *localStructInfo
	TargetTable   string
	ForeignKeyCol string
	ReferencesCol string
	IsHasOne      bool
}

type structFieldInfo struct {
	GoName       string
	Column       string
	SQLType      string
	IsPointer    bool
	IsPrimaryKey bool
	IsDeletedAt  bool
}

type localStructInfo struct {
	VarName      string
	TypeName     string
	TableName    string
	Fields       []structFieldInfo
	FieldByGo    map[string]structFieldInfo
	FieldByCol   map[string]structFieldInfo
	Associations map[string]*structAssocInfo
	DeletedAtCol string
	NamedType    *types.Named
}

type procVarContext struct {
	ReturnVarNames              map[string]bool
	SliceVars                   map[string]bool
	LocalStructs                map[string]*localStructInfo
	ReturnStruct                *localStructInfo
	LocalSliceLits              map[string]*ast.CompositeLit
	MapDestVars                 map[string]bool
	GormResultVars              map[string]bool
	GormResultNeedsRowsAffected map[string]bool
	NeedsLastQueryRowsAffected  bool
	SubqueryVars                map[string]ast.Expr
	CursorVars                  map[string]bool
	StructPKInit                map[string]string
}

type gormQueryKind int

const (
	gormQueryNone gormQueryKind = iota
	gormQueryExec
	gormQuerySelectInto
	gormQuerySelectResult
	gormQueryCursor
)

type gormParsedQuery struct {
	Kind        gormQueryKind
	SQL         string
	IsMultiline bool
	IntoVars    []string
	IsSelect    bool
	DestName    string
	ResultCols  []returnColSpec
}

func toSnakeCase(name string) string {
	if name == "" {
		return ""
	}
	var out strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		isUpper := r >= 'A' && r <= 'Z'
		if isUpper {
			if i > 0 {
				prev := runes[i-1]
				prevLower := prev >= 'a' && prev <= 'z'
				prevDigit := prev >= '0' && prev <= '9'
				nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
				if prevLower || prevDigit || (prev >= 'A' && prev <= 'Z' && nextLower) {
					out.WriteByte('_')
				}
			}
			out.WriteRune(r + ('a' - 'A'))
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func parseGormTagInfo(rawTag string) (col string, ignore bool, isPK bool) {
	col, ignore, isPK, _, _ = parseGormTagFull(rawTag)
	return col, ignore, isPK
}

func parseGormTagFull(rawTag string) (col string, ignore bool, isPK bool, foreignKey string, references string) {
	if rawTag == "" {
		return "", false, false, "", ""
	}
	gormTag := reflect.StructTag(rawTag).Get("gorm")
	if strings.TrimSpace(gormTag) == "-" {
		return "", true, false, "", ""
	}
	for _, part := range strings.Split(gormTag, ";") {
		p := strings.TrimSpace(part)
		lower := strings.ToLower(p)
		switch {
		case strings.HasPrefix(lower, "column:"):
			col = strings.TrimSpace(p[len("column:"):])
		case lower == "primarykey" || lower == "primary_key":
			isPK = true
		case strings.HasPrefix(lower, "foreignkey:"):
			foreignKey = strings.TrimSpace(p[len("foreignkey:"):])
		case strings.HasPrefix(lower, "foreign_key:"):
			foreignKey = strings.TrimSpace(p[len("foreign_key:"):])
		case strings.HasPrefix(lower, "references:"):
			references = strings.TrimSpace(p[len("references:"):])
		}
	}
	return col, false, isPK, foreignKey, references
}

func isGormDeletedAtType(t types.Type) bool {
	if t == nil {
		return false
	}
	for {
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
			continue
		}
		break
	}
	named, ok := t.(*types.Named)
	if !ok || named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "gorm.io/gorm" && named.Obj().Name() == "DeletedAt"
}

func isGormDeletedAtAST(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gorm" && sel.Sel.Name == "DeletedAt" {
			return true
		}
	}
	return false
}

func isExcludedNonModelStruct(t types.Type) bool {
	if t == nil {
		return true
	}
	for {
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
			continue
		}
		break
	}
	named, ok := t.(*types.Named)
	if !ok || named == nil || named.Obj() == nil {
		return false
	}
	if named.Obj().Pkg() != nil {
		pkgPath := named.Obj().Pkg().Path()
		if pkgPath == "time" || pkgPath == "database/sql" || pkgPath == "gorm.io/gorm/clause" {
			return true
		}
		if pkgPath == "gorm.io/gorm" && named.Obj().Name() != "Model" {
			return true
		}
	}
	return false
}

func isAssociationFieldType(t types.Type) bool {
	if t == nil {
		return false
	}
	unwrapped := t
	for {
		if ptr, ok := unwrapped.(*types.Pointer); ok {
			unwrapped = ptr.Elem()
			continue
		}
		if sl, ok := unwrapped.(*types.Slice); ok {
			unwrapped = sl.Elem()
			continue
		}
		break
	}
	if isExcludedNonModelStruct(unwrapped) {
		return false
	}
	_, isStruct := unwrapped.Underlying().(*types.Struct)
	return isStruct
}

func isNullableSQLType(t types.Type) bool {
	if t == nil {
		return false
	}
	if _, isPtr := t.(*types.Pointer); isPtr {
		return true
	}
	if isGormDeletedAtType(t) {
		return true
	}
	if named, ok := t.(*types.Named); ok && named != nil && named.Obj() != nil && named.Obj().Pkg() != nil {
		if named.Obj().Pkg().Path() == "database/sql" && strings.HasPrefix(named.Obj().Name(), "Null") {
			return true
		}
	}
	return false
}

func astStructFieldTypeMap(st *ast.StructType, dialect string) map[string]struct {
	sqlType string
	isPtr   bool
} {
	res := make(map[string]struct {
		sqlType string
		isPtr   bool
	})
	if st == nil || st.Fields == nil {
		return res
	}
	for _, field := range st.Fields.List {
		_, isPtr := field.Type.(*ast.StarExpr)
		if isGormDeletedAtAST(field.Type) {
			isPtr = true
		}
		sqlTyp := resolveSQLParamType(field.Type, dialect)
		for _, name := range field.Names {
			res[name.Name] = struct {
				sqlType string
				isPtr   bool
			}{sqlType: sqlTyp, isPtr: isPtr}
		}
	}
	return res
}

func findASTStructDecl(proc *parser.Procedure, typeName string, named *types.Named) *ast.StructType {
	if proc != nil && proc.Program != nil && proc.Program.StructDecls != nil && named != nil {
		if st, ok := proc.Program.StructDecls[named]; ok && st != nil {
			return st
		}
	}
	if proc != nil && proc.File != nil && typeName != "" {
		for _, decl := range proc.File.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name.Name != typeName {
					continue
				}
				if st, ok := ts.Type.(*ast.StructType); ok {
					return st
				}
			}
		}
	}
	if proc != nil && proc.Pkg != nil && typeName != "" {
		for _, f := range proc.Pkg.Syntax {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.TYPE {
					continue
				}
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name.Name != typeName {
						continue
					}
					if st, ok := ts.Type.(*ast.StructType); ok {
						return st
					}
				}
			}
		}
	}
	return nil
}

func findASTTableNameMethod(proc *parser.Procedure, typeName string) string {
	if proc == nil || typeName == "" {
		return ""
	}
	checkFile := func(f *ast.File) string {
		if f == nil {
			return ""
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name == nil || fd.Name.Name != "TableName" || fd.Recv == nil || len(fd.Recv.List) == 0 || fd.Body == nil {
				continue
			}
			recvType := fd.Recv.List[0].Type
			if star, ok := recvType.(*ast.StarExpr); ok {
				recvType = star.X
			}
			if id, ok := recvType.(*ast.Ident); ok && id.Name == typeName {
				for _, st := range fd.Body.List {
					if ret, ok := st.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
						if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if unq, err := strconv.Unquote(lit.Value); err == nil && unq != "" {
								return unq
							}
						}
					}
				}
			}
		}
		return ""
	}
	if tbl := checkFile(proc.File); tbl != "" {
		return tbl
	}
	if proc.Pkg != nil {
		for _, f := range proc.Pkg.Syntax {
			if tbl := checkFile(f); tbl != "" {
				return tbl
			}
		}
	}
	return ""
}

func primaryKeyColumn(ls *localStructInfo, fallbackFirstField bool) (col string, goName string) {
	if ls == nil || len(ls.Fields) == 0 {
		return "", ""
	}
	for _, fi := range ls.Fields {
		if fi.IsPrimaryKey {
			return fi.Column, fi.GoName
		}
	}
	for _, fi := range ls.Fields {
		if strings.EqualFold(fi.Column, "id") {
			return fi.Column, fi.GoName
		}
	}
	if fallbackFirstField {
		return ls.Fields[0].Column, ls.Fields[0].GoName
	}
	return "", ""
}

func buildLocalStructInfoFromTypes(proc *parser.Procedure, varName string, t types.Type, dialect string) *localStructInfo {
	return buildLocalStructInfoFromTypesWithSeen(proc, varName, t, dialect, make(map[*types.Named]bool))
}

func buildLocalStructInfoFromTypesWithSeen(proc *parser.Procedure, varName string, t types.Type, dialect string, seen map[*types.Named]bool) *localStructInfo {
	if t == nil || isExcludedNonModelStruct(t) {
		return nil
	}
	unwrapped := t
	for {
		if ptr, ok := unwrapped.(*types.Pointer); ok {
			unwrapped = ptr.Elem()
			continue
		}
		if sl, ok := unwrapped.(*types.Slice); ok {
			unwrapped = sl.Elem()
			continue
		}
		break
	}
	if isExcludedNonModelStruct(unwrapped) {
		return nil
	}
	st, ok := unwrapped.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var named *types.Named
	typeName := ""
	tableName := ""
	if n, ok := unwrapped.(*types.Named); ok && n != nil && n.Obj() != nil {
		named = n
		if seen[n] {
			return nil
		}
		seen[n] = true
		defer delete(seen, n)
		typeName = n.Obj().Name()
		if proc != nil {
			tableName = parser.ResolveTypeTableName(proc.Program, n)
		}
		if tableName == "" {
			tableName = parser.DefaultGormTableName(typeName)
		}
	}

	astSt := findASTStructDecl(proc, typeName, named)
	astTypes := astStructFieldTypeMap(astSt, dialect)

	info := &localStructInfo{
		VarName:      varName,
		TypeName:     typeName,
		TableName:    tableName,
		FieldByGo:    make(map[string]structFieldInfo),
		FieldByCol:   make(map[string]structFieldInfo),
		Associations: make(map[string]*structAssocInfo),
		NamedType:    named,
	}

	type pendingAssoc struct {
		fieldName  string
		fieldType  types.Type
		foreignKey string
		references string
	}
	var pendingAssocs []pendingAssoc

	var collectFields func(s *types.Struct, aMap map[string]struct {
		sqlType string
		isPtr   bool
	})
	collectFields = func(s *types.Struct, aMap map[string]struct {
		sqlType string
		isPtr   bool
	}) {
		for i := 0; i < s.NumFields(); i++ {
			f := s.Field(i)
			if !f.Exported() {
				continue
			}
			col, ignore, isPK, fkTag, refTag := parseGormTagFull(s.Tag(i))
			if ignore {
				continue
			}
			if f.Embedded() {
				ft := f.Type()
				if ptr, ok := ft.(*types.Pointer); ok {
					ft = ptr.Elem()
				}
				if embSt, ok := ft.Underlying().(*types.Struct); ok && !isExcludedNonModelStruct(ft) {
					var embNamed *types.Named
					embName := ""
					if n, ok := ft.(*types.Named); ok && n != nil && n.Obj() != nil {
						embNamed = n
						embName = n.Obj().Name()
					}
					embAstMap := astStructFieldTypeMap(findASTStructDecl(proc, embName, embNamed), dialect)
					collectFields(embSt, embAstMap)
					continue
				}
			}
			if isAssociationFieldType(f.Type()) {
				pendingAssocs = append(pendingAssocs, pendingAssoc{
					fieldName:  f.Name(),
					fieldType:  f.Type(),
					foreignKey: fkTag,
					references: refTag,
				})
				continue
			}
			if col == "" {
				col = toSnakeCase(f.Name())
			}
			isDelAt := isGormDeletedAtType(f.Type())
			isPtr := isNullableSQLType(f.Type())
			var sqlType string
			if at, ok := aMap[f.Name()]; ok {
				sqlType = at.sqlType
				isPtr = at.isPtr || isDelAt
			} else if dialect == "mysql" {
				sqlType = goTypeToMySQLSQL(f.Type(), f.Name())
			} else {
				sqlType = goTypeToPostgresSQL(f.Type())
			}
			if isDelAt {
				info.DeletedAtCol = col
			}
			fi := structFieldInfo{
				GoName:       f.Name(),
				Column:       col,
				SQLType:      sqlType,
				IsPointer:    isPtr,
				IsPrimaryKey: isPK,
				IsDeletedAt:  isDelAt,
			}
			info.Fields = append(info.Fields, fi)
			info.FieldByGo[f.Name()] = fi
			info.FieldByCol[strings.ToLower(col)] = fi
			if _, exists := info.FieldByCol[strings.ToLower(f.Name())]; !exists {
				info.FieldByCol[strings.ToLower(f.Name())] = fi
			}
		}
	}
	collectFields(st, astTypes)

	parentPK, _ := primaryKeyColumn(info, false)
	if parentPK == "" {
		parentPK = "id"
	}

	for _, pa := range pendingAssocs {
		targetStruct := buildLocalStructInfoFromTypesWithSeen(proc, pa.fieldName, pa.fieldType, dialect, seen)
		targetTable := ""
		if targetStruct != nil && targetStruct.TableName != "" {
			targetTable = targetStruct.TableName
		} else if proc != nil {
			targetTable = parser.ResolveTypeTableName(proc.Program, pa.fieldType)
		}
		targetPK, _ := primaryKeyColumn(targetStruct, false)
		if targetPK == "" {
			targetPK = "id"
		}

		assoc := &structAssocInfo{
			FieldName:    pa.fieldName,
			TargetType:   pa.fieldType,
			TargetStruct: targetStruct,
			TargetTable:  targetTable,
		}

		// Determine BelongsTo vs HasOne/HasMany and FK/Ref columns
		if pa.foreignKey != "" {
			if fi, ok := info.FieldByGo[pa.foreignKey]; ok {
				assoc.ForeignKeyCol = fi.Column
				assoc.ReferencesCol = targetPK
				assoc.IsHasOne = false
			} else if fi, ok := info.FieldByCol[strings.ToLower(pa.foreignKey)]; ok {
				assoc.ForeignKeyCol = fi.Column
				assoc.ReferencesCol = targetPK
				assoc.IsHasOne = false
			} else if targetStruct != nil {
				if fi, ok := targetStruct.FieldByGo[pa.foreignKey]; ok {
					assoc.ForeignKeyCol = fi.Column
					assoc.ReferencesCol = parentPK
					assoc.IsHasOne = true
				} else if fi, ok := targetStruct.FieldByCol[strings.ToLower(pa.foreignKey)]; ok {
					assoc.ForeignKeyCol = fi.Column
					assoc.ReferencesCol = parentPK
					assoc.IsHasOne = true
				} else {
					assoc.ForeignKeyCol = toSnakeCase(pa.foreignKey)
					assoc.ReferencesCol = targetPK
				}
			} else {
				assoc.ForeignKeyCol = toSnakeCase(pa.foreignKey)
				assoc.ReferencesCol = targetPK
			}
		} else if fi, ok := info.FieldByGo[pa.fieldName+"ID"]; ok {
			assoc.ForeignKeyCol = fi.Column
			assoc.ReferencesCol = targetPK
			assoc.IsHasOne = false
		} else if targetStruct != nil && typeName != "" {
			if fi, ok := targetStruct.FieldByGo[typeName+"ID"]; ok {
				assoc.ForeignKeyCol = fi.Column
				assoc.ReferencesCol = parentPK
				assoc.IsHasOne = true
			} else {
				assoc.ForeignKeyCol = toSnakeCase(pa.fieldName) + "_id"
				assoc.ReferencesCol = targetPK
				assoc.IsHasOne = false
			}
		} else {
			assoc.ForeignKeyCol = toSnakeCase(pa.fieldName) + "_id"
			assoc.ReferencesCol = targetPK
			assoc.IsHasOne = false
		}

		if pa.references != "" {
			refStruct := targetStruct
			if assoc.IsHasOne {
				refStruct = info
			}
			if refStruct != nil {
				if fi, ok := refStruct.FieldByGo[pa.references]; ok {
					assoc.ReferencesCol = fi.Column
				} else if fi, ok := refStruct.FieldByCol[strings.ToLower(pa.references)]; ok {
					assoc.ReferencesCol = fi.Column
				} else {
					assoc.ReferencesCol = toSnakeCase(pa.references)
				}
			} else {
				assoc.ReferencesCol = toSnakeCase(pa.references)
			}
		}

		info.Associations[pa.fieldName] = assoc
	}

	if len(info.Fields) == 0 && len(info.Associations) == 0 {
		return nil
	}
	return info
}

func buildLocalStructInfoFromAST(proc *parser.Procedure, varName string, typeExpr ast.Expr, dialect string) *localStructInfo {
	if typeExpr == nil {
		return nil
	}
	if star, ok := typeExpr.(*ast.StarExpr); ok {
		typeExpr = star.X
	}
	if arr, ok := typeExpr.(*ast.ArrayType); ok {
		typeExpr = arr.Elt
		if star, ok := typeExpr.(*ast.StarExpr); ok {
			typeExpr = star.X
		}
	}
	// If proc has full type info, try resolving named type via proc.Program first!
	var st *ast.StructType
	typeName := ""
	switch te := typeExpr.(type) {
	case *ast.StructType:
		st = te
	case *ast.Ident:
		typeName = te.Name
		if proc != nil && proc.Program != nil {
			for _, named := range proc.Program.NamedTypes {
				if named.Obj() != nil && named.Obj().Name() == typeName {
					if info := buildLocalStructInfoFromTypes(proc, varName, named, dialect); info != nil {
						return info
					}
				}
			}
		}
		st = findASTStructDecl(proc, typeName, nil)
	case *ast.SelectorExpr:
		typeName = te.Sel.Name
		if proc != nil && proc.Program != nil {
			for _, named := range proc.Program.NamedTypes {
				if named.Obj() != nil && named.Obj().Name() == typeName {
					if info := buildLocalStructInfoFromTypes(proc, varName, named, dialect); info != nil {
						return info
					}
				}
			}
		}
		st = findASTStructDecl(proc, typeName, nil)
	}
	if st == nil || st.Fields == nil {
		return nil
	}
	tableName := ""
	if typeName != "" {
		tableName = findASTTableNameMethod(proc, typeName)
		if tableName == "" {
			tableName = parser.DefaultGormTableName(typeName)
		}
	}

	info := &localStructInfo{
		VarName:      varName,
		TypeName:     typeName,
		TableName:    tableName,
		FieldByGo:    make(map[string]structFieldInfo),
		FieldByCol:   make(map[string]structFieldInfo),
		Associations: make(map[string]*structAssocInfo),
	}

	addField := func(fi structFieldInfo) {
		info.Fields = append(info.Fields, fi)
		info.FieldByGo[fi.GoName] = fi
		info.FieldByCol[strings.ToLower(fi.Column)] = fi
		if _, exists := info.FieldByCol[strings.ToLower(fi.GoName)]; !exists {
			info.FieldByCol[strings.ToLower(fi.GoName)] = fi
		}
		if fi.IsDeletedAt {
			info.DeletedAtCol = fi.Column
		}
	}

	for _, field := range st.Fields.List {
		// Handle embedded gorm.Model in raw AST mode
		if len(field.Names) == 0 {
			if sel, ok := field.Type.(*ast.SelectorExpr); ok {
				if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gorm" && sel.Sel.Name == "Model" {
					tsType := "DATETIME"
					if dialect == "postgres" {
						tsType = "TIMESTAMP"
					}
					addField(structFieldInfo{GoName: "ID", Column: "id", SQLType: "BIGINT", IsPrimaryKey: true})
					addField(structFieldInfo{GoName: "CreatedAt", Column: "created_at", SQLType: tsType})
					addField(structFieldInfo{GoName: "UpdatedAt", Column: "updated_at", SQLType: tsType})
					addField(structFieldInfo{GoName: "DeletedAt", Column: "deleted_at", SQLType: tsType, IsPointer: true, IsDeletedAt: true})
				}
			}
			continue
		}
		rawTag := ""
		if field.Tag != nil {
			if unq, err := strconv.Unquote(field.Tag.Value); err == nil {
				rawTag = unq
			}
		}
		colTag, ignore, isPK, _, _ := parseGormTagFull(rawTag)
		if ignore {
			continue
		}
		isDelAt := isGormDeletedAtAST(field.Type)
		_, isPtr := field.Type.(*ast.StarExpr)
		if isDelAt {
			isPtr = true
		}
		sqlTyp := resolveSQLParamType(field.Type, dialect)
		for _, name := range field.Names {
			if !ast.IsExported(name.Name) {
				continue
			}
			col := colTag
			if col == "" {
				col = toSnakeCase(name.Name)
			}
			addField(structFieldInfo{
				GoName:       name.Name,
				Column:       col,
				SQLType:      sqlTyp,
				IsPointer:    isPtr,
				IsPrimaryKey: isPK,
				IsDeletedAt:  isDelAt,
			})
		}
	}
	if len(info.Fields) == 0 {
		return nil
	}
	return info
}

func isMapLitExpr(expr ast.Expr) (*ast.CompositeLit, bool) {
	if expr == nil {
		return nil, false
	}
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		expr = u.X
	}
	comp, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	_, isMap := comp.Type.(*ast.MapType)
	return comp, isMap
}

func isSliceLitExpr(expr ast.Expr, varCtx *procVarContext) (*ast.CompositeLit, bool) {
	if expr == nil {
		return nil, false
	}
	if comp, ok := expr.(*ast.CompositeLit); ok {
		if arr, isArr := comp.Type.(*ast.ArrayType); isArr && arr.Len == nil {
			return comp, true
		}
	}
	if id, ok := expr.(*ast.Ident); ok && varCtx != nil && varCtx.LocalSliceLits != nil {
		if comp, exists := varCtx.LocalSliceLits[id.Name]; exists && comp != nil {
			return comp, true
		}
	}
	return nil, false
}

func isStructLitExpr(expr ast.Expr) (*ast.CompositeLit, bool) {
	if expr == nil {
		return nil, false
	}
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		expr = u.X
	}
	comp, ok := expr.(*ast.CompositeLit)
	if !ok || comp.Type == nil {
		return nil, false
	}
	switch comp.Type.(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.StructType:
		return comp, true
	}
	return nil, false
}

func isZeroLitExpr(expr ast.Expr) bool {
	if expr == nil {
		return true
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.INT:
			v, err := strconv.ParseInt(e.Value, 0, 64)
			return err == nil && v == 0
		case token.FLOAT:
			v, err := strconv.ParseFloat(e.Value, 64)
			return err == nil && v == 0
		case token.STRING:
			u, err := strconv.Unquote(e.Value)
			return err == nil && u == ""
		}
	case *ast.Ident:
		return e.Name == "false" || e.Name == "nil"
	case *ast.UnaryExpr:
		if e.Op == token.SUB || e.Op == token.ADD {
			return isZeroLitExpr(e.X)
		}
	}
	return false
}

func isGormGenericRootCall(call *ast.CallExpr) (ast.Expr, bool) {
	if call == nil {
		return nil, false
	}
	idx, ok := call.Fun.(*ast.IndexExpr)
	if !ok {
		return nil, false
	}
	sel, ok := idx.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "G" {
		return nil, false
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gorm" {
		return idx.Index, true
	}
	return nil, false
}

func isGormTerminalMethod(name string) bool {
	switch name {
	case "First", "Take", "Last", "Find", "Scan", "Pluck", "Count", "Exec", "Rows":
		return true
	}
	return false
}

func isGormChainMethod(name string) bool {
	switch name {
	case "WithContext", "Unscoped", "Exec", "Raw", "Table", "Model",
		"Select", "Omit", "Distinct", "Where", "Or", "Not", "Joins", "InnerJoins",
		"Group", "Having", "Order", "Limit", "Offset", "Clauses",
		"Row", "Rows", "Scan", "First", "Take", "Last", "Find", "Pluck", "Count":
		return true
	}
	return false
}

// collectGormChainSteps walks a GORM call chain outermost -> innermost and returns steps in innermost -> outermost order.
func collectGormChainSteps(expr ast.Expr) (steps []gormChainStep, isGeneric bool, ok bool) {
	if expr == nil {
		return nil, false, false
	}
	if sel, isSel := expr.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Error" {
		expr = sel.X
	}
	outerCall, isCall := expr.(*ast.CallExpr)
	if !isCall {
		return nil, false, false
	}
	var rev []gormChainStep
	cur := outerCall
	for cur != nil {
		if genType, isGen := isGormGenericRootCall(cur); isGen {
			rev = append(rev, gormChainStep{name: "G", call: cur, genericTypeExpr: genType})
			isGeneric = true
			cur = nil
			break
		}
		sel, isSel := cur.Fun.(*ast.SelectorExpr)
		if !isSel {
			return nil, false, false
		}
		if !isGormChainMethod(sel.Sel.Name) {
			return nil, false, false
		}
		rev = append(rev, gormChainStep{name: sel.Sel.Name, call: cur})
		if nextCall, isNextCall := sel.X.(*ast.CallExpr); isNextCall {
			cur = nextCall
		} else {
			cur = nil
		}
	}
	if len(rev) == 0 {
		return nil, false, false
	}
	steps = make([]gormChainStep, len(rev))
	for i := range rev {
		steps[i] = rev[len(rev)-1-i]
	}
	return steps, isGeneric, true
}

func isNonTerminalGormBuilderExpr(expr ast.Expr) bool {
	steps, _, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return false
	}
	last := steps[len(steps)-1]
	if isGormTerminalMethod(last.name) || last.name == "Row" {
		return false
	}
	// Must contain at least one builder method (Table, Model, Select, Where, Joins, G, etc.)
	for _, st := range steps {
		switch st.name {
		case "G", "Table", "Model", "Select", "Where", "Or", "Not", "Joins", "InnerJoins",
			"Group", "Having", "Order", "Limit", "Offset", "Distinct", "Clauses", "Unscoped":
			return true
		}
	}
	return false
}

func isGormRowsCallExpr(expr ast.Expr) bool {
	steps, _, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return false
	}
	return steps[len(steps)-1].name == "Rows"
}

func isGormDBResultCallExpr(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
		return false
	}
	steps, isGen, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 || isGen {
		return false
	}
	last := steps[len(steps)-1]
	switch last.name {
	case "First", "Take", "Last", "Find", "Scan", "Pluck", "Count", "Exec":
		return true
	}
	return false
}

func collectProcVarContext(proc *parser.Procedure, fn *ast.FuncDecl, analysis *CallGraphAnalyzer, dialect string) *procVarContext {
	ctx := &procVarContext{
		ReturnVarNames:              make(map[string]bool),
		SliceVars:                   make(map[string]bool),
		LocalStructs:                make(map[string]*localStructInfo),
		LocalSliceLits:              make(map[string]*ast.CompositeLit),
		MapDestVars:                 make(map[string]bool),
		GormResultVars:              make(map[string]bool),
		GormResultNeedsRowsAffected: make(map[string]bool),
		SubqueryVars:                make(map[string]ast.Expr),
		CursorVars:                  make(map[string]bool),
		StructPKInit:                make(map[string]string),
	}
	if analysis != nil && analysis.ReturnsResult {
		ctx.ReturnVarNames["res"] = true
	}

	// 1. Collect procedure return variable names (skipping returns inside Transaction / Joins closures)
	if fn != nil && fn.Body != nil && analysis != nil && analysis.ReturnsResult {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, isFuncLit := n.(*ast.FuncLit); isFuncLit {
				return false
			}
			if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
				if id, ok := ret.Results[0].(*ast.Ident); ok && id.Name != "nil" && id.Name != "err" && id.Name != "true" && id.Name != "false" {
					ctx.ReturnVarNames[id.Name] = true
				}
			}
			return true
		})
	}

	// 2. Collect return struct metadata if procedure returns a struct or []Struct
	if proc != nil && proc.Type != nil && proc.Type.Results() != nil {
		results := proc.Type.Results()
		for i := 0; i < results.Len(); i++ {
			rt := results.At(i).Type()
			if rt.String() == "error" {
				continue
			}
			if info := buildLocalStructInfoFromTypes(proc, "res", rt, dialect); info != nil {
				ctx.ReturnStruct = info
				break
			}
		}
	} else if fn != nil && fn.Type != nil && fn.Type.Results != nil {
		for _, field := range fn.Type.Results.List {
			te := field.Type
			if arr, ok := te.(*ast.ArrayType); ok {
				te = arr.Elt
			}
			if info := buildLocalStructInfoFromAST(proc, "res", te, dialect); info != nil {
				ctx.ReturnStruct = info
				break
			}
		}
	}

	// 3. Collect slice variables, map dest vars, and local non-return struct variables from InlinedVarTypes
	if proc != nil && proc.InlinedVarTypes != nil {
		for varName, t := range proc.InlinedVarTypes {
			if t == nil || varName == "_" || varName == "err" || varName == "tx" || varName == "ctx" {
				continue
			}
			if _, isSlice := t.Underlying().(*types.Slice); isSlice {
				ctx.SliceVars[varName] = true
				continue
			}
			if _, isMap := t.Underlying().(*types.Map); isMap {
				ctx.MapDestVars[varName] = true
				continue
			}
			if ctx.ReturnVarNames[varName] {
				continue
			}
			if info := buildLocalStructInfoFromTypes(proc, varName, t, dialect); info != nil {
				ctx.LocalStructs[varName] = info
			}
		}
	}

	// 4. Inspect AST body for var declarations, short declarations, GORM result handles, subqueries, cursors, slice/map literals
	if fn != nil && fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.GenDecl:
				if node.Tok != token.VAR {
					return true
				}
				for _, spec := range node.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for idx, name := range vs.Names {
						if name.Name == "_" || name.Name == "err" || name.Name == "tx" || name.Name == "ctx" {
							continue
						}
						if _, isArr := vs.Type.(*ast.ArrayType); isArr {
							ctx.SliceVars[name.Name] = true
							if idx < len(vs.Values) {
								if comp, ok := isSliceLitExpr(vs.Values[idx], nil); ok {
									ctx.LocalSliceLits[name.Name] = comp
								}
							}
							continue
						}
						if _, isMap := vs.Type.(*ast.MapType); isMap {
							ctx.MapDestVars[name.Name] = true
							continue
						}
						if idx < len(vs.Values) {
							val := vs.Values[idx]
							if comp, ok := isSliceLitExpr(val, nil); ok {
								ctx.SliceVars[name.Name] = true
								ctx.LocalSliceLits[name.Name] = comp
								continue
							}
							if _, ok := isMapLitExpr(val); ok {
								ctx.MapDestVars[name.Name] = true
								continue
							}
							if isNonTerminalGormBuilderExpr(val) {
								ctx.SubqueryVars[name.Name] = val
								continue
							}
							if isGormDBResultCallExpr(val) {
								ctx.GormResultVars[name.Name] = true
								continue
							}
							if isGormRowsCallExpr(val) {
								ctx.CursorVars[name.Name] = true
								continue
							}
						}
						if ctx.ReturnVarNames[name.Name] || ctx.LocalStructs[name.Name] != nil {
							continue
						}
						typeExpr := vs.Type
						if typeExpr == nil && idx < len(vs.Values) {
							val := vs.Values[idx]
							if u, ok := val.(*ast.UnaryExpr); ok && u.Op == token.AND {
								val = u.X
							}
							if comp, ok := val.(*ast.CompositeLit); ok {
								typeExpr = comp.Type
							}
						}
						if info := buildLocalStructInfoFromAST(proc, name.Name, typeExpr, dialect); info != nil {
							ctx.LocalStructs[name.Name] = info
						}
					}
				}
			case *ast.AssignStmt:
				if len(node.Lhs) >= 1 && len(node.Rhs) == 1 {
					rhs := node.Rhs[0]
					if id, ok := node.Lhs[0].(*ast.Ident); ok && id.Name != "_" && id.Name != "err" && id.Name != "tx" && id.Name != "ctx" {
						if isGormRowsCallExpr(rhs) {
							ctx.CursorVars[id.Name] = true
						} else if isNonTerminalGormBuilderExpr(rhs) {
							ctx.SubqueryVars[id.Name] = rhs
						} else if isGormDBResultCallExpr(rhs) {
							ctx.GormResultVars[id.Name] = true
						} else if steps, isGen, okChain := collectGormChainSteps(rhs); okChain && isGen && len(steps) > 0 {
							lastStep := steps[len(steps)-1]
							if lastStep.name == "Find" {
								ctx.SliceVars[id.Name] = true
							} else if lastStep.name == "First" || lastStep.name == "Take" || lastStep.name == "Last" {
								if !ctx.ReturnVarNames[id.Name] && ctx.LocalStructs[id.Name] == nil {
									var info *localStructInfo
									if genT := proc.ResolveGenericCallType(steps[0].call); genT != nil {
										info = buildLocalStructInfoFromTypes(proc, id.Name, genT, dialect)
									}
									if info == nil && steps[0].genericTypeExpr != nil {
										info = buildLocalStructInfoFromAST(proc, id.Name, steps[0].genericTypeExpr, dialect)
									}
									if info != nil {
										ctx.LocalStructs[id.Name] = info
									}
								}
							}
						}
					}
				}
				if node.Tok != token.DEFINE {
					return true
				}
				for i, lhs := range node.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Name == "_" || id.Name == "err" || id.Name == "tx" || id.Name == "ctx" {
						continue
					}
					if i < len(node.Rhs) {
						rhs := node.Rhs[i]
						if comp, ok := isSliceLitExpr(rhs, nil); ok {
							ctx.SliceVars[id.Name] = true
							ctx.LocalSliceLits[id.Name] = comp
							continue
						}
						if _, ok := isMapLitExpr(rhs); ok {
							ctx.MapDestVars[id.Name] = true
							continue
						}
						if ctx.ReturnVarNames[id.Name] || ctx.LocalStructs[id.Name] != nil || ctx.GormResultVars[id.Name] || ctx.SubqueryVars[id.Name] != nil || ctx.CursorVars[id.Name] {
							continue
						}
						if u, ok := rhs.(*ast.UnaryExpr); ok && u.Op == token.AND {
							rhs = u.X
						}
						if comp, ok := rhs.(*ast.CompositeLit); ok {
							if info := buildLocalStructInfoFromAST(proc, id.Name, comp.Type, dialect); info != nil {
								ctx.LocalStructs[id.Name] = info
							}
						}
					}
				}
			}
			return true
		})

		// 5. Detect references to <resultVar>.RowsAffected or positive errors.Is(<resultVar>.Error / err, gorm.ErrRecordNotFound / sql.ErrNoRows)
		negatedCalls := make(map[*ast.CallExpr]bool)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if un, ok := n.(*ast.UnaryExpr); ok && un.Op == token.NOT {
				inner := un.X
				for {
					if p, ok := inner.(*ast.ParenExpr); ok {
						inner = p.X
						continue
					}
					break
				}
				if c, ok := inner.(*ast.CallExpr); ok {
					negatedCalls[c] = true
				}
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if xId, ok := node.X.(*ast.Ident); ok && ctx.GormResultVars[xId.Name] && node.Sel.Name == "RowsAffected" {
					ctx.GormResultNeedsRowsAffected[xId.Name] = true
				}
			case *ast.CallExpr:
				if targetName, isBareErr, ok := isErrorsIsNotFoundCall(node); ok {
					if isBareErr {
						if !negatedCalls[node] {
							ctx.NeedsLastQueryRowsAffected = true
						}
					} else if ctx.GormResultVars[targetName] {
						ctx.GormResultNeedsRowsAffected[targetName] = true
					}
				}
			}
			return true
		})
	}

	return ctx
}

// isNotFoundSentinelExpr returns true iff expr is `gorm.ErrRecordNotFound` or `sql.ErrNoRows`.
func isNotFoundSentinelExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return (pkgId.Name == "gorm" && sel.Sel.Name == "ErrRecordNotFound") ||
		(pkgId.Name == "sql" && sel.Sel.Name == "ErrNoRows")
}

// isErrorsIsNotFoundCall checks whether call is `errors.Is(<target>, gorm.ErrRecordNotFound|sql.ErrNoRows)`.
// Returns (resultVarName, false, true) for `<resultVar>.Error` or ("err", true, true) for bare `err`.
func isErrorsIsNotFoundCall(call *ast.CallExpr) (targetName string, isBareErr bool, ok bool) {
	if call == nil || len(call.Args) != 2 {
		return "", false, false
	}
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	if !isSel || sel.Sel.Name != "Is" {
		return "", false, false
	}
	pkgId, isPkg := sel.X.(*ast.Ident)
	if !isPkg || pkgId.Name != "errors" {
		return "", false, false
	}
	if !isNotFoundSentinelExpr(call.Args[1]) {
		return "", false, false
	}
	if id, isId := call.Args[0].(*ast.Ident); isId && id.Name == "err" {
		return "err", true, true
	}
	if arg0Sel, isArg0Sel := call.Args[0].(*ast.SelectorExpr); isArg0Sel && arg0Sel.Sel.Name == "Error" {
		if xId, isXId := arg0Sel.X.(*ast.Ident); isXId {
			return xId.Name, false, true
		}
	}
	return "", false, false
}

func (ctx *procVarContext) isNonScalarVar(name string) bool {
	if ctx == nil {
		return false
	}
	return ctx.LocalStructs[name] != nil ||
		ctx.SliceVars[name] ||
		ctx.MapDestVars[name] ||
		ctx.GormResultVars[name] ||
		ctx.SubqueryVars[name] != nil ||
		ctx.CursorVars[name] ||
		(ctx.ReturnVarNames[name] && ctx.ReturnStruct != nil)
}

func recordStructPKInitFromCompLit(varCtx *procVarContext, varName string, ls *localStructInfo, comp *ast.CompositeLit, extractArg func(ast.Expr) string) {
	if varCtx == nil || ls == nil || comp == nil {
		return
	}
	_, pkGoName := primaryKeyColumn(ls, false)
	if pkGoName == "" {
		delete(varCtx.StructPKInit, varName)
		return
	}
	for _, elt := range comp.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if keyId, ok := kv.Key.(*ast.Ident); ok && keyId.Name == pkGoName {
				if isZeroLitExpr(kv.Value) {
					delete(varCtx.StructPKInit, varName)
				} else {
					varCtx.StructPKInit[varName] = extractArg(kv.Value)
				}
				return
			}
		}
	}
	delete(varCtx.StructPKInit, varName)
}

func extractStructPKValFromCompLit(ls *localStructInfo, comp *ast.CompositeLit, extractArg func(ast.Expr) string) (pkCol string, pkVal string) {
	if ls == nil || comp == nil {
		return "", ""
	}
	pkCol, pkGoName := primaryKeyColumn(ls, false)
	if pkCol == "" || pkGoName == "" {
		return "", ""
	}
	for _, elt := range comp.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if keyId, ok := kv.Key.(*ast.Ident); ok && keyId.Name == pkGoName {
				if !isZeroLitExpr(kv.Value) {
					return pkCol, extractArg(kv.Value)
				}
			}
		}
	}
	return "", ""
}

// substitutePlaceholders replaces `?` placeholders outside single/double-quoted SQL literals.
func substitutePlaceholders(query string, args []string) string {
	if len(args) == 0 || !strings.Contains(query, "?") {
		return query
	}
	var out strings.Builder
	out.Grow(len(query) + 32)
	argIdx := 0
	for i := 0; i < len(query); {
		ch := query[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			end := skipQuotedSpan(query, i)
			out.WriteString(query[i:end])
			i = end
			continue
		}
		if ch == '?' && argIdx < len(args) {
			out.WriteString(args[argIdx])
			argIdx++
			i++
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

// substitutePlaceholdersSmart replaces `?` placeholders with full support for slices, subqueries, and clause.Table bindings.
func substitutePlaceholdersSmart(
	query string,
	args []ast.Expr,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
	tableBindings map[string]string,
) string {
	if len(args) == 0 || !strings.Contains(query, "?") {
		return query
	}
	var out strings.Builder
	out.Grow(len(query) + 64)
	argIdx := 0
	for i := 0; i < len(query); {
		ch := query[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			end := skipQuotedSpan(query, i)
			out.WriteString(query[i:end])
			i = end
			continue
		}
		if ch == '?' && argIdx < len(args) {
			a := args[argIdx]
			argIdx++

			// Check clause.Table binding (e.g. joinTable, curTable in Generics Joins callback)
			if tableBindings != nil {
				if id, ok := a.(*ast.Ident); ok {
					if tbl, exists := tableBindings[id.Name]; exists {
						out.WriteString(tbl)
						i++
						continue
					}
				}
			}

			// Check if inside `(...)` already (e.g. `join (?) q` or `Table("(?) as u", q)`)
			prevNonSpace := byte(0)
			for k := i - 1; k >= 0; k-- {
				if !isSQLSpace(query[k]) {
					prevNonSpace = query[k]
					break
				}
			}
			nextNonSpace := byte(0)
			for k := i + 1; k < len(query); k++ {
				if !isSQLSpace(query[k]) {
					nextNonSpace = query[k]
					break
				}
			}
			insideParens := prevNonSpace == '(' && nextNonSpace == ')'

			// Check subquery builder (local var or inline builder)
			if subExpr, ok := resolveSubqueryExpr(a, varCtx); ok {
				subSQL := buildSubquerySQL(proc, subExpr, dialect, varCtx, extractArg, declareStructField)
				if subSQL != "" {
					if insideParens {
						out.WriteString(subSQL)
					} else {
						out.WriteString("(" + subSQL + ")")
					}
					i++
					continue
				}
			}

			// Check slice literal or local slice var
			if comp, ok := isSliceLitExpr(a, varCtx); ok {
				var elts []string
				for _, elt := range comp.Elts {
					elts = append(elts, extractArg(elt))
				}
				if insideParens {
					out.WriteString(strings.Join(elts, ", "))
				} else {
					out.WriteString("(" + strings.Join(elts, ", ") + ")")
				}
				i++
				continue
			}

			out.WriteString(extractArg(a))
			i++
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func resolveSubqueryExpr(expr ast.Expr, varCtx *procVarContext) (ast.Expr, bool) {
	if expr == nil {
		return nil, false
	}
	if id, ok := expr.(*ast.Ident); ok && varCtx != nil && varCtx.SubqueryVars != nil {
		if sub, exists := varCtx.SubqueryVars[id.Name]; exists && sub != nil {
			return sub, true
		}
	}
	if isNonTerminalGormBuilderExpr(expr) {
		return expr, true
	}
	return nil, false
}

func countPlaceholdersOutsideQuotes(query string) int {
	cnt := 0
	for i := 0; i < len(query); {
		ch := query[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(query, i)
			continue
		}
		if ch == '?' {
			cnt++
		}
		i++
	}
	return cnt
}

func hasTopLevelOR(cond string) bool {
	upper := strings.ToUpper(cond)
	depth := 0
	for i := 0; i < len(upper); {
		ch := upper[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(upper, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, "OR") {
			return true
		}
		i++
	}
	return false
}

func extractSQLStringLit(expr ast.Expr) (string, bool) {
	if expr == nil {
		return "", false
	}
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	if unq, err := strconv.Unquote(lit.Value); err == nil {
		return unq, true
	}
	return strings.Trim(lit.Value, "`\""), true
}

func extractTableBaseAndAlias(tableExpr string) (base string, alias string) {
	trimmed := strings.TrimSpace(tableExpr)
	if trimmed == "" {
		return "", ""
	}
	// Find last top-level whitespace outside parens/quotes
	depth := 0
	var tokens []string
	tokStart := 0
	for i := 0; i < len(trimmed); {
		c := trimmed[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedSpan(trimmed, i)
			continue
		}
		if c == '(' {
			depth++
			i++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && isSQLSpace(c) {
			if i > tokStart {
				tokens = append(tokens, trimmed[tokStart:i])
			}
			for i < len(trimmed) && isSQLSpace(trimmed[i]) {
				i++
			}
			tokStart = i
			continue
		}
		i++
	}
	if tokStart < len(trimmed) {
		tokens = append(tokens, trimmed[tokStart:])
	}
	if len(tokens) == 1 {
		return tokens[0], ""
	}
	if len(tokens) == 2 {
		return tokens[0], tokens[1]
	}
	if len(tokens) == 3 && strings.EqualFold(tokens[1], "AS") {
		return tokens[0], tokens[2]
	}
	return trimmed, ""
}

func parseLockingClause(arg ast.Expr) string {
	if arg == nil {
		return ""
	}
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	comp, ok := arg.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	typeName := ""
	switch te := comp.Type.(type) {
	case *ast.SelectorExpr:
		typeName = te.Sel.Name
	case *ast.Ident:
		typeName = te.Name
	}
	if typeName != "Locking" {
		return ""
	}
	strength := ""
	table := ""
	options := ""
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch keyId.Name {
		case "Strength":
			if s, ok := extractSQLStringLit(kv.Value); ok {
				strength = strings.TrimSpace(s)
			}
		case "Options":
			if s, ok := extractSQLStringLit(kv.Value); ok {
				options = strings.TrimSpace(s)
			}
		case "Table":
			if tblComp, ok := kv.Value.(*ast.CompositeLit); ok {
				for _, tElt := range tblComp.Elts {
					if tkv, ok := tElt.(*ast.KeyValueExpr); ok {
						if tid, ok := tkv.Key.(*ast.Ident); ok && tid.Name == "Name" {
							if s, ok := extractSQLStringLit(tkv.Value); ok {
								table = strings.TrimSpace(s)
							}
						}
					}
				}
			}
		}
	}
	if strength == "" {
		strength = "UPDATE"
	}
	clauseStr := "FOR " + strings.ToUpper(strength)
	if table != "" {
		clauseStr += " OF " + table
	}
	if options != "" {
		clauseStr += " " + strings.ToUpper(options)
	}
	return clauseStr
}

func parseOrderByClause(arg ast.Expr, varCtx *procVarContext, extractArg func(ast.Expr) string) string {
	if arg == nil {
		return ""
	}
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	comp, ok := arg.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	typeName := ""
	switch te := comp.Type.(type) {
	case *ast.SelectorExpr:
		typeName = te.Sel.Name
	case *ast.Ident:
		typeName = te.Name
	}
	if typeName != "OrderBy" {
		return ""
	}

	var exprSQL string
	var cols []string
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch keyId.Name {
		case "Expression":
			val := kv.Value
			if u, ok := val.(*ast.UnaryExpr); ok && u.Op == token.AND {
				val = u.X
			}
			if exprComp, ok := val.(*ast.CompositeLit); ok {
				sqlStr := ""
				withoutParens := false
				var vars []ast.Expr
				for _, eElt := range exprComp.Elts {
					ekv, ok := eElt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					ekId, ok := ekv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					switch ekId.Name {
					case "SQL":
						if s, ok := extractSQLStringLit(ekv.Value); ok {
							sqlStr = s
						}
					case "WithoutParentheses":
						if id, ok := ekv.Value.(*ast.Ident); ok && id.Name == "true" {
							withoutParens = true
						}
					case "Vars":
						if vComp, ok := ekv.Value.(*ast.CompositeLit); ok {
							vars = vComp.Elts
						}
					}
				}
				if sqlStr != "" {
					var argStrs []string
					for _, v := range vars {
						if sComp, isSlice := isSliceLitExpr(v, varCtx); isSlice {
							var elts []string
							for _, se := range sComp.Elts {
								elts = append(elts, extractArg(se))
							}
							joined := strings.Join(elts, ",")
							if withoutParens {
								argStrs = append(argStrs, joined)
							} else {
								argStrs = append(argStrs, "("+joined+")")
							}
						} else {
							argStrs = append(argStrs, extractArg(v))
						}
					}
					exprSQL = substitutePlaceholders(sqlStr, argStrs)
				}
			}
		case "Columns":
			if cComp, ok := kv.Value.(*ast.CompositeLit); ok {
				for _, cElt := range cComp.Elts {
					if colComp, ok := cElt.(*ast.CompositeLit); ok {
						colName := ""
						desc := false
						for _, cf := range colComp.Elts {
							ckv, ok := cf.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							ckId, ok := ckv.Key.(*ast.Ident)
							if !ok {
								continue
							}
							switch ckId.Name {
							case "Column":
								if colSub, ok := ckv.Value.(*ast.CompositeLit); ok {
									for _, sf := range colSub.Elts {
										if skv, ok := sf.(*ast.KeyValueExpr); ok {
											if sid, ok := skv.Key.(*ast.Ident); ok && sid.Name == "Name" {
												if s, ok := extractSQLStringLit(skv.Value); ok {
													colName = s
												}
											}
										}
									}
								}
							case "Desc":
								if id, ok := ckv.Value.(*ast.Ident); ok && id.Name == "true" {
									desc = true
								}
							}
						}
						if colName != "" {
							if desc {
								cols = append(cols, colName+" DESC")
							} else {
								cols = append(cols, colName)
							}
						}
					}
				}
			}
		}
	}
	if exprSQL != "" {
		return exprSQL
	}
	if len(cols) > 0 {
		return strings.Join(cols, ", ")
	}
	return ""
}

func splitSelectTopLevelColumns(query string) []string {
	trimmed := strings.TrimSpace(query)
	upper := strings.ToUpper(trimmed)
	if !strings.HasPrefix(upper, "SELECT") {
		return nil
	}
	rest := strings.TrimSpace(trimmed[len("SELECT"):])
	restUpper := strings.ToUpper(rest)
	if strings.HasPrefix(restUpper, "DISTINCT") && (len(rest) == len("DISTINCT") || isSQLSpace(rest[len("DISTINCT")])) {
		rest = strings.TrimSpace(rest[len("DISTINCT"):])
	} else if strings.HasPrefix(restUpper, "ALL") && (len(rest) == len("ALL") || isSQLSpace(rest[len("ALL")])) {
		rest = strings.TrimSpace(rest[len("ALL"):])
	}
	idxFrom := findTopLevelFrom("SELECT " + rest)
	selectList := rest
	if idxFrom != -1 {
		selectList = strings.TrimSpace(rest[:idxFrom-len("SELECT ")])
	} else {
		selectList = strings.TrimSpace(strings.TrimSuffix(rest, ";"))
	}
	if selectList == "" {
		return nil
	}
	return splitTopLevelArgs(selectList)
}

func extractColumnAliasOrName(colExpr string) string {
	expr := strings.TrimSpace(colExpr)
	upper := strings.ToUpper(expr)
	depth := 0
	lastAsIdx := -1
	for i := 0; i < len(upper); {
		ch := upper[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(upper, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, "AS") {
			lastAsIdx = i
		}
		i++
	}
	if lastAsIdx != -1 {
		alias := strings.TrimSpace(expr[lastAsIdx+2:])
		return strings.Trim(alias, "`\"'")
	}
	lastSpaceAtDepth0 := -1
	depth = 0
	for i := 0; i < len(expr); {
		ch := expr[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(expr, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && isSQLSpace(ch) {
			lastSpaceAtDepth0 = i
		}
		i++
	}
	if lastSpaceAtDepth0 != -1 {
		trailing := strings.Trim(strings.TrimSpace(expr[lastSpaceAtDepth0+1:]), "`\"'")
		before := strings.TrimSpace(expr[:lastSpaceAtDepth0])
		if isValidImplicitSQLAlias(before, trailing) {
			return trailing
		}
	}
	if dotIdx := strings.LastIndexByte(expr, '.'); dotIdx != -1 && !strings.ContainsAny(expr[dotIdx+1:], "() ") {
		return strings.Trim(expr[dotIdx+1:], "`\"'")
	}
	return strings.Trim(expr, "`\"'")
}

func isValidImplicitSQLAlias(before, trailing string) bool {
	if before == "" || trailing == "" {
		return false
	}
	first := trailing[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || first == '_') {
		return false
	}
	for i := 0; i < len(trailing); i++ {
		if !isIdentByte(trailing[i]) {
			return false
		}
	}
	switch strings.ToUpper(trailing) {
	case "END", "NULL", "TRUE", "FALSE", "AND", "OR", "NOT", "IS", "ASC", "DESC",
		"CASE", "WHEN", "THEN", "ELSE", "IN", "LIKE", "BETWEEN", "FROM", "AS":
		return false
	}
	lastCh := before[len(before)-1]
	switch lastCh {
	case '+', '-', '*', '/', '%', '=', '<', '>', '!', '|', '&', '^', ',', '(':
		return false
	}
	wordStart := len(before)
	for wordStart > 0 && isIdentByte(before[wordStart-1]) {
		wordStart--
	}
	prevWord := strings.ToUpper(before[wordStart:])
	switch prevWord {
	case "NOT", "DISTINCT", "ALL", "CASE", "WHEN", "THEN", "ELSE", "AND", "OR", "IS", "IN", "LIKE", "BETWEEN", "AS":
		return false
	}
	return true
}

func matchColumnsToStructFields(cols []string, ls *localStructInfo) ([]structFieldInfo, bool) {
	if ls == nil || len(cols) == 0 {
		return nil, false
	}
	var matched []structFieldInfo
	allMatched := true
	for _, col := range cols {
		colName := strings.ToLower(extractColumnAliasOrName(col))
		if fi, ok := ls.FieldByCol[colName]; ok {
			matched = append(matched, fi)
			continue
		}
		allMatched = false
		break
	}
	if allMatched && len(matched) == len(cols) {
		return matched, true
	}
	if len(cols) == len(ls.Fields) {
		return ls.Fields, true
	}
	return nil, false
}

func resolveDestIdentName(expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				expr = e.X
				continue
			}
		case *ast.StarExpr:
			expr = e.X
			continue
		}
		break
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func resolveModelExprStruct(proc *parser.Procedure, call *ast.CallExpr, arg ast.Expr, varCtx *procVarContext, dialect string) *localStructInfo {
	if call != nil && proc != nil {
		if t := proc.ResolveModelType(call); t != nil {
			if ls := buildLocalStructInfoFromTypes(proc, "", t, dialect); ls != nil {
				return ls
			}
		}
	}
	if arg == nil {
		return nil
	}
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	if id, ok := arg.(*ast.Ident); ok {
		if varCtx != nil {
			if ls, ok := varCtx.LocalStructs[id.Name]; ok && ls != nil {
				return ls
			}
			if varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil {
				return varCtx.ReturnStruct
			}
		}
		if proc != nil && proc.InlinedVarTypes != nil {
			if t, ok := proc.InlinedVarTypes[id.Name]; ok {
				if ls := buildLocalStructInfoFromTypes(proc, id.Name, t, dialect); ls != nil {
					return ls
				}
			}
		}
	}
	if comp, ok := arg.(*ast.CompositeLit); ok && comp.Type != nil {
		if ls := buildLocalStructInfoFromAST(proc, "", comp.Type, dialect); ls != nil {
			return ls
		}
	}
	return nil
}

func resolveModelExprTableName(proc *parser.Procedure, arg ast.Expr, varCtx *procVarContext) string {
	if arg == nil {
		return ""
	}
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	if id, ok := arg.(*ast.Ident); ok {
		if varCtx != nil {
			if ls, ok := varCtx.LocalStructs[id.Name]; ok && ls.TableName != "" {
				return ls.TableName
			}
			if varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil && varCtx.ReturnStruct.TableName != "" {
				return varCtx.ReturnStruct.TableName
			}
		}
		if proc != nil && proc.InlinedVarTypes != nil {
			if t, ok := proc.InlinedVarTypes[id.Name]; ok {
				if tbl := parser.ResolveTypeTableName(proc.Program, t); tbl != "" {
					return tbl
				}
			}
		}
	}
	if comp, ok := arg.(*ast.CompositeLit); ok {
		typeName := ""
		switch te := comp.Type.(type) {
		case *ast.Ident:
			typeName = te.Name
		case *ast.SelectorExpr:
			typeName = te.Sel.Name
		}
		if typeName != "" {
			if tbl := findASTTableNameMethod(proc, typeName); tbl != "" {
				return tbl
			}
			return parser.DefaultGormTableName(typeName)
		}
	}
	return ""
}

type gormChainStep struct {
	name            string
	call            *ast.CallExpr
	genericTypeExpr ast.Expr
}

type gormWhereTerm struct {
	op   string // "AND" or "OR"
	cond string
}

type joinedAssocRecord struct {
	assocName    string
	alias        string
	targetStruct *localStructInfo
	selectedCols []string // if non-empty, only project these columns
}

func formatWhereTerms(terms []gormWhereTerm) string {
	if len(terms) == 0 {
		return ""
	}
	whereExpr := ""
	hasTopOr := false
	for idx, wt := range terms {
		cond := wt.cond
		if idx == 0 {
			whereExpr = cond
			hasTopOr = hasTopLevelOR(cond)
			continue
		}
		if wt.op == "AND" {
			if hasTopOr {
				whereExpr = "(" + whereExpr + ")"
				hasTopOr = false
			}
			if hasTopLevelOR(cond) {
				cond = "(" + cond + ")"
			}
			whereExpr += " AND " + cond
		} else {
			whereExpr += " OR " + cond
			hasTopOr = true
		}
	}
	return whereExpr
}

func buildConditionSQL(
	op string,
	negate bool,
	args []ast.Expr,
	qualPrefix string,
	pkCol string,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
	tableBindings map[string]string,
	isInline bool,
) string {
	if len(args) == 0 {
		return ""
	}
	if pkCol == "" {
		pkCol = "id"
	}

	qualifyCol := func(col string) string {
		if qualPrefix != "" && !strings.Contains(col, ".") {
			return qualPrefix + col
		}
		return col
	}

	resolveColName := func(key string, ls *localStructInfo) string {
		if ls != nil {
			if fi, ok := ls.FieldByGo[key]; ok {
				return fi.Column
			}
			if fi, ok := ls.FieldByCol[strings.ToLower(key)]; ok {
				return fi.Column
			}
		}
		if !strings.ContainsAny(key, " .()") {
			for _, r := range key {
				if r >= 'A' && r <= 'Z' {
					return toSnakeCase(key)
				}
			}
		}
		return key
	}

	// 1. String literal condition
	if strLit, ok := extractSQLStringLit(args[0]); ok {
		if isInline {
			if len(args) > 1 || strings.ContainsAny(strLit, " \t\n\r?=<>()") {
				cond := substitutePlaceholdersSmart(strLit, args[1:], proc, dialect, varCtx, extractArg, declareStructField, tableBindings)
				if negate {
					return "NOT (" + cond + ")"
				}
				return cond
			}
			// Plain string PK like First(&user, "10") or First(&user, "uuid-123")
			if negate {
				return fmt.Sprintf("%s <> %s", qualifyCol(pkCol), extractArg(args[0]))
			}
			return fmt.Sprintf("%s = %s", qualifyCol(pkCol), extractArg(args[0]))
		}
		// Shorthand: Not("name", []string{...}) or Not("name", "jinzhu")
		if countPlaceholdersOutsideQuotes(strLit) == 0 && !strings.ContainsAny(strLit, " \t\n\r=<>!()") && len(args) == 2 {
			col := qualifyCol(resolveColName(strLit, modelStruct))
			if sComp, isSlice := isSliceLitExpr(args[1], varCtx); isSlice {
				var elts []string
				for _, e := range sComp.Elts {
					elts = append(elts, extractArg(e))
				}
				if negate {
					return fmt.Sprintf("%s NOT IN (%s)", col, strings.Join(elts, ", "))
				}
				return fmt.Sprintf("%s IN (%s)", col, strings.Join(elts, ", "))
			}
			if negate {
				return fmt.Sprintf("%s <> %s", col, extractArg(args[1]))
			}
			return fmt.Sprintf("%s = %s", col, extractArg(args[1]))
		}
		cond := substitutePlaceholdersSmart(strLit, args[1:], proc, dialect, varCtx, extractArg, declareStructField, tableBindings)
		if negate {
			return "NOT (" + cond + ")"
		}
		return cond
	}

	// 2. Slice of primary keys: []int{1, 2, 3} / []int64{20, 21, 22}
	if sComp, ok := isSliceLitExpr(args[0], varCtx); ok {
		var elts []string
		for _, e := range sComp.Elts {
			elts = append(elts, extractArg(e))
		}
		if negate {
			return fmt.Sprintf("%s NOT IN (%s)", qualifyCol(pkCol), strings.Join(elts, ", "))
		}
		return fmt.Sprintf("%s IN (%s)", qualifyCol(pkCol), strings.Join(elts, ", "))
	}

	// 3. Map condition: map[string]interface{}{"name": "jinzhu", "age": 0}
	if mComp, ok := isMapLitExpr(args[0]); ok {
		var parts []string
		for _, elt := range mComp.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			kStr, ok := extractSQLStringLit(kv.Key)
			if !ok {
				continue
			}
			col := qualifyCol(resolveColName(kStr, modelStruct))
			if sComp, isSlice := isSliceLitExpr(kv.Value, varCtx); isSlice {
				var elts []string
				for _, se := range sComp.Elts {
					elts = append(elts, extractArg(se))
				}
				if negate {
					parts = append(parts, fmt.Sprintf("%s NOT IN (%s)", col, strings.Join(elts, ", ")))
				} else {
					parts = append(parts, fmt.Sprintf("%s IN (%s)", col, strings.Join(elts, ", ")))
				}
				continue
			}
			if id, isId := kv.Value.(*ast.Ident); isId && id.Name == "nil" {
				if negate {
					parts = append(parts, fmt.Sprintf("%s IS NOT NULL", col))
				} else {
					parts = append(parts, fmt.Sprintf("%s IS NULL", col))
				}
				continue
			}
			val := extractArg(kv.Value)
			if negate {
				parts = append(parts, fmt.Sprintf("%s <> %s", col, val))
			} else {
				parts = append(parts, fmt.Sprintf("%s = %s", col, val))
			}
		}
		joined := strings.Join(parts, " AND ")
		if op == "OR" && len(parts) > 1 {
			return "(" + joined + ")"
		}
		return joined
	}

	// 4. Struct literal condition: &User{Name: "jinzhu", Age: 20} or User{...} with optional explicit field list args[1:]
	if stComp, ok := isStructLitExpr(args[0]); ok {
		condStruct := buildLocalStructInfoFromAST(proc, "", stComp.Type, dialect)
		if condStruct == nil {
			condStruct = modelStruct
		}
		// Index provided key-values in AST order
		type kvPair struct {
			key string
			val ast.Expr
		}
		var pairs []kvPair
		valByKeyLower := make(map[string]ast.Expr)
		for _, elt := range stComp.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if keyId, ok := kv.Key.(*ast.Ident); ok {
					pairs = append(pairs, kvPair{key: keyId.Name, val: kv.Value})
					valByKeyLower[strings.ToLower(keyId.Name)] = kv.Value
					colName := resolveColName(keyId.Name, condStruct)
					valByKeyLower[strings.ToLower(colName)] = kv.Value
				}
			}
		}

		var parts []string
		if len(args) > 1 {
			// Explicit struct search fields: db.Where(&User{Name: "jinzhu"}, "name", "Age")
			for _, fArg := range args[1:] {
				fName, ok := extractSQLStringLit(fArg)
				if !ok {
					continue
				}
				colName := resolveColName(fName, condStruct)
				col := qualifyCol(colName)
				var valStr string
				if valExpr, exists := valByKeyLower[strings.ToLower(fName)]; exists {
					valStr = extractArg(valExpr)
				} else if valExpr, exists := valByKeyLower[strings.ToLower(colName)]; exists {
					valStr = extractArg(valExpr)
				} else {
					// Zero value for omitted field!
					sqlType := "BIGINT"
					if condStruct != nil {
						if fi, ok := condStruct.FieldByGo[fName]; ok {
							sqlType = fi.SQLType
						} else if fi, ok := condStruct.FieldByCol[strings.ToLower(colName)]; ok {
							sqlType = fi.SQLType
						}
					}
					valStr = defaultZeroValueForSQLType(sqlType)
					if valStr == "" {
						valStr = "0"
					}
					if dialect == "mysql" && valStr == "FALSE" {
						valStr = "0"
					}
				}
				if negate {
					parts = append(parts, fmt.Sprintf("%s <> %s", col, valStr))
				} else {
					parts = append(parts, fmt.Sprintf("%s = %s", col, valStr))
				}
			}
		} else {
			// Default struct condition: skip zero-value literal fields!
			for _, kv := range pairs {
				if isZeroLitExpr(kv.val) {
					continue
				}
				col := qualifyCol(resolveColName(kv.key, condStruct))
				valStr := extractArg(kv.val)
				if negate {
					parts = append(parts, fmt.Sprintf("%s <> %s", col, valStr))
				} else {
					parts = append(parts, fmt.Sprintf("%s = %s", col, valStr))
				}
			}
		}

		joined := strings.Join(parts, " AND ")
		if op == "OR" && len(parts) > 1 {
			return "(" + joined + ")"
		}
		return joined
	}

	// 5. Scalar primary key(s): First(&user, 10) or Find(&users, 1, 2, 3)
	if len(args) > 1 {
		var elts []string
		for _, a := range args {
			elts = append(elts, extractArg(a))
		}
		if negate {
			return fmt.Sprintf("%s NOT IN (%s)", qualifyCol(pkCol), strings.Join(elts, ", "))
		}
		return fmt.Sprintf("%s IN (%s)", qualifyCol(pkCol), strings.Join(elts, ", "))
	}
	if negate {
		return fmt.Sprintf("%s <> %s", qualifyCol(pkCol), extractArg(args[0]))
	}
	return fmt.Sprintf("%s = %s", qualifyCol(pkCol), extractArg(args[0]))
}

// buildSubquerySQL compiles a non-terminal GORM builder chain (traditional or generic) into a SELECT SQL string.
func buildSubquerySQL(
	proc *parser.Procedure,
	expr ast.Expr,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) string {
	sqlStr, _ := buildSubquerySQLWithCols(proc, expr, dialect, varCtx, extractArg, declareStructField)
	return sqlStr
}

func buildSubquerySQLWithCols(
	proc *parser.Procedure,
	expr ast.Expr,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) (string, []string) {
	steps, isGeneric, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return "", nil
	}
	var (
		tableName     string
		selectExpr    string
		explicitCols  []string
		distinct      bool
		whereTerms    []gormWhereTerm
		joins         []string
		groupBy       string
		havingClauses []string
		orders        []string
		limitExpr     string
		hasLimit      bool
		offsetExpr    string
		unscoped      bool
		modelStruct   *localStructInfo
	)

	if isGeneric && steps[0].name == "G" {
		if genT := proc.ResolveGenericCallType(steps[0].call); genT != nil {
			modelStruct = buildLocalStructInfoFromTypes(proc, "", genT, dialect)
		}
		if modelStruct == nil && steps[0].genericTypeExpr != nil {
			modelStruct = buildLocalStructInfoFromAST(proc, "", steps[0].genericTypeExpr, dialect)
		}
		if modelStruct != nil && modelStruct.TableName != "" {
			tableName = modelStruct.TableName
		}
	}

	for _, st := range steps {
		args := st.call.Args
		switch st.name {
		case "G", "WithContext":
		case "Unscoped":
			unscoped = true
		case "Table":
			if len(args) > 0 {
				if tbl, ok := extractSQLStringLit(args[0]); ok {
					tableName = substitutePlaceholdersSmart(tbl, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil)
				}
			}
		case "Model":
			if len(args) > 0 {
				if ms := resolveModelExprStruct(proc, st.call, args[0], varCtx, dialect); ms != nil {
					modelStruct = ms
					if ms.TableName != "" {
						tableName = ms.TableName
					}
				} else if tbl := proc.ResolveModelTableName(st.call); tbl != "" {
					tableName = tbl
				} else if tbl := resolveModelExprTableName(proc, args[0], varCtx); tbl != "" {
					tableName = tbl
				}
			}
		case "Select":
			sel, cols := parseSelectStepArgs(args, isGeneric, modelStruct, proc, dialect, varCtx, extractArg, declareStructField)
			if sel != "" {
				selectExpr = sel
				explicitCols = cols
			}
		case "Distinct":
			distinct = true
			if len(args) > 0 {
				sel, cols := parseSelectStepArgs(args, isGeneric, modelStruct, proc, dialect, varCtx, extractArg, declareStructField)
				if sel != "" {
					selectExpr = sel
					explicitCols = cols
				}
			}
		case "Where":
			pkCol, _ := primaryKeyColumn(modelStruct, false)
			if c := buildConditionSQL("AND", false, args, "", pkCol, modelStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: c})
			}
		case "Or":
			pkCol, _ := primaryKeyColumn(modelStruct, false)
			if c := buildConditionSQL("OR", false, args, "", pkCol, modelStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				whereTerms = append(whereTerms, gormWhereTerm{op: "OR", cond: c})
			}
		case "Not":
			pkCol, _ := primaryKeyColumn(modelStruct, false)
			if c := buildConditionSQL("AND", true, args, "", pkCol, modelStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: c})
			}
		case "Joins":
			if len(args) > 0 {
				if j, ok := extractSQLStringLit(args[0]); ok {
					joins = append(joins, substitutePlaceholdersSmart(j, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil))
				}
			}
		case "Group":
			if len(args) > 0 {
				if g, ok := extractSQLStringLit(args[0]); ok {
					groupBy = strings.TrimSpace(g)
				}
			}
		case "Having":
			if len(args) > 0 {
				if h, ok := extractSQLStringLit(args[0]); ok {
					havingClauses = append(havingClauses, substitutePlaceholdersSmart(h, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil))
				}
			}
		case "Order":
			if len(args) > 0 {
				if o, ok := extractSQLStringLit(args[0]); ok {
					orders = append(orders, strings.TrimSpace(o))
				}
			}
		case "Limit":
			if len(args) > 0 {
				val := strings.TrimSpace(extractArg(args[0]))
				if val == "-1" {
					hasLimit = false
					limitExpr = ""
				} else {
					hasLimit = true
					limitExpr = val
				}
			}
		case "Offset":
			if len(args) > 0 {
				val := strings.TrimSpace(extractArg(args[0]))
				if val == "-1" {
					offsetExpr = ""
				} else {
					offsetExpr = val
				}
			}
		}
	}

	if tableName == "" {
		return "", nil
	}
	if modelStruct != nil && modelStruct.DeletedAtCol != "" && !unscoped {
		whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: modelStruct.DeletedAtCol + " IS NULL"})
	}
	if selectExpr == "" {
		if modelStruct != nil && len(modelStruct.Fields) > 0 {
			var cols []string
			for _, fi := range modelStruct.Fields {
				cols = append(cols, fi.Column)
			}
			selectExpr = strings.Join(cols, ", ")
		} else {
			selectExpr = "*"
		}
	}

	var sb strings.Builder
	sb.WriteString("SELECT ")
	if distinct {
		sb.WriteString("DISTINCT ")
	}
	sb.WriteString(selectExpr)
	sb.WriteString(" FROM ")
	sb.WriteString(tableName)
	for _, j := range joins {
		sb.WriteString(" ")
		sb.WriteString(strings.TrimSpace(j))
	}
	if len(whereTerms) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(formatWhereTerms(whereTerms))
	}
	if groupBy != "" {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(groupBy)
	}
	if len(havingClauses) > 0 {
		sb.WriteString(" HAVING ")
		sb.WriteString(strings.Join(havingClauses, " AND "))
	}
	if len(orders) > 0 {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(strings.Join(orders, ", "))
	}
	if hasLimit && limitExpr != "" {
		sb.WriteString(" LIMIT ")
		sb.WriteString(limitExpr)
	} else if dialect == "mysql" && offsetExpr != "" {
		sb.WriteString(" LIMIT 18446744073709551615")
	}
	if offsetExpr != "" {
		sb.WriteString(" OFFSET ")
		sb.WriteString(offsetExpr)
	}
	sqlStr := strings.TrimSpace(sb.String())
	if dialect == "mysql" {
		sqlStr = normalizeQueryForMySQL(sqlStr)
	} else {
		sqlStr = normalizeQueryForPostgres(sqlStr)
	}
	return strings.TrimSpace(sqlStr), explicitCols
}

func parseSelectStepArgs(
	args []ast.Expr,
	isGeneric bool,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) (string, []string) {
	if len(args) == 0 {
		return "", nil
	}
	// Handle Select([]string{"name", "age"})
	if sComp, ok := isSliceLitExpr(args[0], varCtx); ok {
		var parts []string
		for _, elt := range sComp.Elts {
			if s, ok := extractSQLStringLit(elt); ok {
				if isGeneric && modelStruct != nil {
					if fi, exists := modelStruct.FieldByGo[s]; exists {
						s = fi.Column
					}
				}
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, ", "), parts
		}
		return "", nil
	}

	s0, ok := extractSQLStringLit(args[0])
	if !ok {
		return "", nil
	}
	if countPlaceholdersOutsideQuotes(s0) > 0 {
		return substitutePlaceholdersSmart(s0, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil), nil
	}
	if len(args) > 1 {
		parts := []string{s0}
		allStr := true
		for _, a := range args[1:] {
			if s, ok := extractSQLStringLit(a); ok {
				parts = append(parts, s)
			} else {
				allStr = false
				break
			}
		}
		if allStr {
			if isGeneric && modelStruct != nil {
				for idx, p := range parts {
					if fi, exists := modelStruct.FieldByGo[p]; exists {
						parts[idx] = fi.Column
					}
				}
			}
			return strings.Join(parts, ", "), parts
		}
	}
	if isGeneric && modelStruct != nil && !strings.ContainsAny(s0, " ,().*") {
		if fi, exists := modelStruct.FieldByGo[s0]; exists {
			s0 = fi.Column
		}
	}
	return s0, splitTopLevelArgs(s0)
}

type parsedGenericJoinTarget struct {
	joinType     string // "INNER", "LEFT", "RIGHT", "CROSS"
	assocName    string
	alias        string
	subqueryExpr ast.Expr
}

func parseGenericJoinTarget(expr ast.Expr) *parsedGenericJoinTarget {
	if expr == nil {
		return nil
	}
	res := &parsedGenericJoinTarget{joinType: "LEFT"}

	var unwrap func(e ast.Expr) bool
	unwrap = func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		switch sel.Sel.Name {
		case "As":
			if len(call.Args) >= 1 {
				if alias, ok := extractSQLStringLit(call.Args[0]); ok {
					res.alias = alias
				}
			}
			return unwrap(sel.X)
		case "Has":
			res.joinType = "INNER"
			if len(call.Args) >= 1 {
				if name, ok := extractSQLStringLit(call.Args[0]); ok {
					res.assocName = name
				}
			}
			return res.assocName != ""
		case "Association":
			if len(call.Args) >= 1 {
				if name, ok := extractSQLStringLit(call.Args[0]); ok {
					res.assocName = name
				}
			}
			if jtSel, ok := sel.X.(*ast.SelectorExpr); ok {
				res.joinType = parseJoinTypeIdent(jtSel.Sel.Name)
			}
			return res.assocName != ""
		case "AssociationFrom":
			if len(call.Args) >= 2 {
				if name, ok := extractSQLStringLit(call.Args[0]); ok {
					res.assocName = name
				}
				res.subqueryExpr = call.Args[1]
			}
			if jtSel, ok := sel.X.(*ast.SelectorExpr); ok {
				res.joinType = parseJoinTypeIdent(jtSel.Sel.Name)
			}
			return res.assocName != ""
		}
		return false
	}

	if !unwrap(expr) {
		return nil
	}
	if res.alias == "" {
		res.alias = strings.ReplaceAll(res.assocName, ".", "__")
	}
	return res
}

func parseJoinTypeIdent(name string) string {
	switch name {
	case "InnerJoin":
		return "INNER"
	case "RightJoin":
		return "RIGHT"
	case "CrossJoin":
		return "CROSS"
	default:
		return "LEFT"
	}
}

func extractJoinBuilderCondsFromDBExpr(
	dbExpr ast.Expr,
	qualPrefix string,
	targetStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) []gormWhereTerm {
	steps, _, ok := collectGormChainSteps(dbExpr)
	if !ok {
		return nil
	}
	pkCol, _ := primaryKeyColumn(targetStruct, false)
	var terms []gormWhereTerm
	for _, st := range steps {
		switch st.name {
		case "Where":
			if c := buildConditionSQL("AND", false, st.call.Args, qualPrefix, pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				terms = append(terms, gormWhereTerm{op: "AND", cond: c})
			}
		case "Or":
			if c := buildConditionSQL("OR", false, st.call.Args, qualPrefix, pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				terms = append(terms, gormWhereTerm{op: "OR", cond: c})
			}
		case "Not":
			if c := buildConditionSQL("AND", true, st.call.Args, qualPrefix, pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				terms = append(terms, gormWhereTerm{op: "AND", cond: c})
			}
		}
	}
	return terms
}

func extractJoinCallbackConds(
	fnLit *ast.FuncLit,
	joinAlias string,
	curTable string,
	targetStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) ([]gormWhereTerm, []string) {
	if fnLit == nil || fnLit.Body == nil {
		return nil, nil
	}
	// Map parameter names: (db, joinTable, curTable)
	var paramNames []string
	if fnLit.Type != nil && fnLit.Type.Params != nil {
		for _, f := range fnLit.Type.Params.List {
			for _, n := range f.Names {
				paramNames = append(paramNames, n.Name)
			}
		}
	}
	tableBindings := make(map[string]string)
	if len(paramNames) >= 2 && paramNames[1] != "_" {
		tableBindings[paramNames[1]] = joinAlias
	}
	if len(paramNames) >= 3 && paramNames[2] != "_" {
		tableBindings[paramNames[2]] = curTable
	}

	pkCol, _ := primaryKeyColumn(targetStruct, false)
	var terms []gormWhereTerm
	var selects []string

	for _, stmt := range fnLit.Body.List {
		es, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		steps, _, ok := collectGormChainSteps(es.X)
		if !ok {
			continue
		}
		for _, st := range steps {
			switch st.name {
			case "Where":
				if c := buildConditionSQL("AND", false, st.call.Args, joinAlias+".", pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, tableBindings, false); c != "" {
					terms = append(terms, gormWhereTerm{op: "AND", cond: c})
				}
			case "Or":
				if c := buildConditionSQL("OR", false, st.call.Args, joinAlias+".", pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, tableBindings, false); c != "" {
					terms = append(terms, gormWhereTerm{op: "OR", cond: c})
				}
			case "Not":
				if c := buildConditionSQL("AND", true, st.call.Args, joinAlias+".", pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, tableBindings, false); c != "" {
					terms = append(terms, gormWhereTerm{op: "AND", cond: c})
				}
			case "Select":
				for _, a := range st.call.Args {
					if s, ok := extractSQLStringLit(a); ok {
						if targetStruct != nil {
							if fi, exists := targetStruct.FieldByGo[s]; exists {
								s = fi.Column
							}
						}
						selects = append(selects, s)
					}
				}
			}
		}
	}
	return terms, selects
}

// parseGormQueryChain is a convenience wrapper returning the first parsed query (kept for compatibility).
func parseGormQueryChain(
	proc *parser.Procedure,
	expr ast.Expr,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(varName string, fi structFieldInfo),
) *gormParsedQuery {
	list := parseGormQueryChains(proc, expr, "", dialect, varCtx, extractArg, declareStructField)
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

// parseGormQueryChains parses raw GORM Exec/Raw calls, .Row().Scan(...) chains,
// Generics gorm.G[T](db) chains, .Rows() cursors, and idiomatic GORM query builder chains
// (including multi-terminal chains like db.Limit(10).Find(&u1).Limit(-1).Find(&u2))
// into one or more dialect-normalized SQL statements.
func parseGormQueryChains(
	proc *parser.Procedure,
	expr ast.Expr,
	lhsDestName string,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(varName string, fi structFieldInfo),
) []*gormParsedQuery {
	steps, isGeneric, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return nil
	}

	normalizeSQL := func(q string, isMultiline bool) string {
		if dialect == "mysql" {
			q = normalizeQueryForMySQL(q)
		} else {
			q = normalizeQueryForPostgres(q)
		}
		if isMultiline {
			q = dedentSQL(q)
		} else {
			q = strings.ReplaceAll(q, "\t", " ")
		}
		return strings.TrimSpace(q)
	}

	applyArgsRaw := func(fragment string, args []ast.Expr) string {
		return substitutePlaceholdersSmart(fragment, args, proc, dialect, varCtx, extractArg, declareStructField, nil)
	}

	// Skip leading WithContext for Raw / Exec detection
	startIdx := 0
	if steps[0].name == "WithContext" && len(steps) > 1 {
		startIdx = 1
	}

	// 1. Check for Raw / Exec based chains (traditional or generic)
	rawStart := startIdx
	if isGeneric && steps[startIdx].name == "G" && startIdx+1 < len(steps) && (steps[startIdx+1].name == "Raw" || steps[startIdx+1].name == "Exec") {
		rawStart = startIdx + 1
	}
	if steps[rawStart].name == "Exec" || steps[rawStart].name == "Raw" {
		rawSteps := steps[rawStart:]
		rawCall := rawSteps[0].call
		sqlArgIdx := 0
		if isGeneric && rawSteps[0].name == "Exec" {
			sqlArgIdx = 1 // Exec(ctx, sql, vals...)
		}
		if len(rawCall.Args) <= sqlArgIdx {
			return nil
		}
		rawSQL, ok := extractSQLStringLit(rawCall.Args[sqlArgIdx])
		if !ok {
			return nil
		}
		isMultiline := strings.Contains(rawSQL, "\n")
		query := rawSQL
		if dialect == "mysql" {
			query = normalizeQueryForMySQL(query)
			if isMultiline {
				query = dedentSQL(query)
			}
			query = applyArgsRaw(query, rawCall.Args[sqlArgIdx+1:])
		} else {
			query = applyArgsRaw(query, rawCall.Args[sqlArgIdx+1:])
			query = normalizeQueryForPostgres(query)
			if isMultiline {
				query = dedentSQL(query)
			}
		}
		query = strings.TrimSpace(query)
		last := rawSteps[len(rawSteps)-1]

		// Raw().Rows()
		if last.name == "Rows" {
			return []*gormParsedQuery{{
				Kind:        gormQueryCursor,
				SQL:         query,
				IsMultiline: isMultiline,
				IsSelect:    true,
			}}
		}

		// Pattern B: tx.Raw("SELECT ...", args...).Row().Scan(&a, &b)
		if len(rawSteps) >= 3 && rawSteps[len(rawSteps)-2].name == "Row" && last.name == "Scan" {
			var outs []string
			for _, arg := range last.call.Args {
				outs = append(outs, extractArg(arg))
			}
			return []*gormParsedQuery{{
				Kind:        gormQuerySelectInto,
				SQL:         query,
				IsMultiline: isMultiline,
				IntoVars:    outs,
				IsSelect:    true,
			}}
		}

		// Pattern C: tx.Raw("SELECT ...", args...).Scan(&dest) or gorm.G[T](db).Raw(...).Scan(ctx, &dest)
		scanArgIdx := 0
		if isGeneric {
			scanArgIdx = 1
		}
		if len(rawSteps) >= 2 && last.name == "Scan" && len(last.call.Args) > scanArgIdx {
			destArg := last.call.Args[scanArgIdx]
			destName := resolveDestIdentName(destArg)
			isRetOrSlice := destName == "" || (varCtx != nil && (varCtx.SliceVars[destName] || varCtx.MapDestVars[destName] || (varCtx.ReturnVarNames[destName] && varCtx.ReturnStruct != nil)))
			if !isRetOrSlice && strings.HasPrefix(strings.ToUpper(query), "SELECT") {
				cols := splitSelectTopLevelColumns(query)
				if destName != "" && varCtx != nil && varCtx.LocalStructs[destName] != nil {
					ls := varCtx.LocalStructs[destName]
					if matchedFields, ok := matchColumnsToStructFields(cols, ls); ok {
						var outs []string
						for _, fi := range matchedFields {
							declareStructField(destName, fi)
							outs = append(outs, "v_"+destName+"_"+fi.GoName)
						}
						return []*gormParsedQuery{{
							Kind:        gormQuerySelectInto,
							SQL:         query,
							IsMultiline: isMultiline,
							IntoVars:    outs,
							IsSelect:    true,
						}}
					}
				} else if len(cols) == 1 && strings.TrimSpace(cols[0]) != "*" && !strings.HasSuffix(strings.TrimSpace(cols[0]), ".*") {
					return []*gormParsedQuery{{
						Kind:        gormQuerySelectInto,
						SQL:         query,
						IsMultiline: isMultiline,
						IntoVars:    []string{extractArg(destArg)},
						IsSelect:    true,
					}}
				}
			}
		}

		if strings.HasPrefix(strings.ToUpper(query), "SELECT") {
			rawDest := ""
			if len(rawSteps) >= 2 && last.name == "Scan" && len(last.call.Args) > scanArgIdx {
				rawDest = resolveDestIdentName(last.call.Args[scanArgIdx])
			}
			var rawRetCols []returnColSpec
			if rawDest != "" && varCtx != nil && varCtx.ReturnVarNames[rawDest] {
				if cols := splitSelectTopLevelColumns(query); len(cols) > 0 && strings.TrimSpace(cols[0]) != "*" && !strings.HasSuffix(strings.TrimSpace(cols[0]), ".*") {
					rawRetCols = inferSelectColReturnSpecs(cols, varCtx.ReturnStruct, dialect)
				}
			}
			return []*gormParsedQuery{{
				Kind:        gormQuerySelectResult,
				SQL:         query,
				IsMultiline: isMultiline,
				IsSelect:    true,
				DestName:    rawDest,
				ResultCols:  rawRetCols,
			}}
		}
		return []*gormParsedQuery{{
			Kind:        gormQueryExec,
			SQL:         query,
			IsMultiline: isMultiline,
			IsSelect:    false,
		}}
	}

	// 2. GORM Query Builder Chain (supports multi-terminal chains like db.Limit(10).Find(&u1).Limit(-1).Find(&u2))
	// Split steps into segments ending at each terminal call
	type terminalSegment struct {
		builderSteps []gormChainStep
		terminal     gormChainStep
		hasRow       bool
	}

	var segments []terminalSegment
	var accumBuilder []gormChainStep
	for i := 0; i < len(steps); i++ {
		st := steps[i]
		if st.name == "Row" && i+1 < len(steps) && steps[i+1].name == "Scan" {
			segSteps := make([]gormChainStep, len(accumBuilder))
			copy(segSteps, accumBuilder)
			segments = append(segments, terminalSegment{
				builderSteps: segSteps,
				terminal:     steps[i+1],
				hasRow:       true,
			})
			i++ // consume Scan
			continue
		}
		switch st.name {
		case "Scan", "First", "Take", "Last", "Find", "Pluck", "Count", "Rows":
			segSteps := make([]gormChainStep, len(accumBuilder))
			copy(segSteps, accumBuilder)
			segments = append(segments, terminalSegment{
				builderSteps: segSteps,
				terminal:     st,
				hasRow:       false,
			})
		default:
			accumBuilder = append(accumBuilder, st)
		}
	}

	if len(segments) == 0 {
		return nil
	}

	var genericStruct *localStructInfo
	if isGeneric && steps[0].name == "G" {
		if genT := proc.ResolveGenericCallType(steps[0].call); genT != nil {
			genericStruct = buildLocalStructInfoFromTypes(proc, lhsDestName, genT, dialect)
		}
		if genericStruct == nil && steps[0].genericTypeExpr != nil {
			genericStruct = buildLocalStructInfoFromAST(proc, lhsDestName, steps[0].genericTypeExpr, dialect)
		}
	}

	var results []*gormParsedQuery

	for segIdx, seg := range segments {
		last := seg.terminal
		hasRow := seg.hasRow

		// Pass 1: Determine destination & model metadata first so Where/Joins/Order/Soft-Delete have full schema info!
		var (
			destExpr    ast.Expr
			destName    string
			destStruct  *localStructInfo
			modelStruct *localStructInfo
			isRetOrSlice bool
		)

		if isGeneric {
			modelStruct = genericStruct
		}
		for _, st := range seg.builderSteps {
			if st.name == "Model" && len(st.call.Args) > 0 {
				if ms := resolveModelExprStruct(proc, st.call, st.call.Args[0], varCtx, dialect); ms != nil {
					modelStruct = ms
				}
			}
		}

		// Determine destination from terminal call (or LHS for Generics API)
		if isGeneric {
			switch last.name {
			case "First", "Take", "Last":
				if lhsDestName == "" || (varCtx != nil && varCtx.ReturnVarNames[lhsDestName]) {
					isRetOrSlice = true
					destStruct = genericStruct
				} else {
					destName = lhsDestName
					if varCtx != nil {
						if ls, ok := varCtx.LocalStructs[lhsDestName]; ok && ls != nil {
							destStruct = ls
						} else if genericStruct != nil {
							copied := *genericStruct
							copied.VarName = lhsDestName
							varCtx.LocalStructs[lhsDestName] = &copied
							destStruct = &copied
						}
					} else {
						destStruct = genericStruct
					}
				}
			case "Find":
				isRetOrSlice = true
				destStruct = genericStruct
			case "Scan":
				if hasRow {
					// handled below
				} else if len(last.call.Args) >= 2 {
					destExpr = last.call.Args[1]
					destName = resolveDestIdentName(destExpr)
				}
			case "Rows":
				destStruct = genericStruct
			}
		} else {
			switch last.name {
			case "Scan":
				if !hasRow && len(last.call.Args) >= 1 {
					destExpr = last.call.Args[0]
					destName = resolveDestIdentName(destExpr)
				}
			case "First", "Take", "Last", "Find":
				if len(last.call.Args) >= 1 {
					destExpr = last.call.Args[0]
					destName = resolveDestIdentName(destExpr)
				}
			case "Pluck":
				if len(last.call.Args) >= 2 {
					destExpr = last.call.Args[1]
					destName = resolveDestIdentName(destExpr)
				}
			}
		}

		if !isGeneric || last.name == "Scan" {
			if destName != "" && varCtx != nil {
				if varCtx.SliceVars[destName] || varCtx.MapDestVars[destName] || (varCtx.ReturnVarNames[destName] && varCtx.ReturnStruct != nil) {
					isRetOrSlice = true
					if varCtx.ReturnVarNames[destName] && varCtx.ReturnStruct != nil {
						destStruct = varCtx.ReturnStruct
					} else if proc != nil && proc.InlinedVarTypes != nil {
						if t, ok := proc.InlinedVarTypes[destName]; ok {
							if ls := buildLocalStructInfoFromTypes(proc, destName, t, dialect); ls != nil {
								destStruct = ls
							}
						}
					}
				} else if ls, ok := varCtx.LocalStructs[destName]; ok {
					destStruct = ls
				}
			} else if destExpr != nil {
				// Inline composite literal destination: e.g. db.First(&Language{}) or db.Find(&User{})
				if comp, ok := isStructLitExpr(destExpr); ok {
					isRetOrSlice = true
					destStruct = buildLocalStructInfoFromAST(proc, "", comp.Type, dialect)
				}
			}
		}

		// Effective schema struct for PK, soft-delete, associations, column lookup
		effectiveStruct := modelStruct
		if effectiveStruct == nil {
			effectiveStruct = destStruct
		}

		// Determine base table name before processing Joins/Where so join ON clauses know the parent table name
		tableName := ""
		if isGeneric && genericStruct != nil && genericStruct.TableName != "" {
			tableName = genericStruct.TableName
		}
		for _, st := range seg.builderSteps {
			switch st.name {
			case "Table":
				if len(st.call.Args) > 0 {
					if tbl, ok := extractSQLStringLit(st.call.Args[0]); ok {
						tableName = substitutePlaceholdersSmart(tbl, st.call.Args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil)
					}
				}
			case "Model":
				if len(st.call.Args) > 0 {
					if tbl := proc.ResolveModelTableName(st.call); tbl != "" {
						tableName = tbl
					} else if tbl := resolveModelExprTableName(proc, st.call.Args[0], varCtx); tbl != "" {
						tableName = tbl
					}
				}
			}
		}
		if tableName == "" && effectiveStruct != nil && effectiveStruct.TableName != "" {
			tableName = effectiveStruct.TableName
		}
		if tableName == "" && destStruct != nil && destStruct.TableName != "" {
			tableName = destStruct.TableName
		}
		if tableName == "" {
			continue
		}

		baseTable, tableAlias := extractTableBaseAndAlias(tableName)
		curTableRef := baseTable
		if tableAlias != "" {
			curTableRef = tableAlias
		}

		// Determine primary key column:
		// explicitPKCol (primaryKey tag or `id`) for WHERE/PK lookup,
		// orderPKCol (with first-field fallback, e.g. Language.Code) for First/Last ORDER BY!
		explicitPKCol, _ := primaryKeyColumn(effectiveStruct, false)
		orderPKCol, _ := primaryKeyColumn(effectiveStruct, true)
		if explicitPKCol == "" && destStruct != nil {
			explicitPKCol, _ = primaryKeyColumn(destStruct, false)
		}
		if orderPKCol == "" && destStruct != nil {
			orderPKCol, _ = primaryKeyColumn(destStruct, true)
		}

		// Pre-check whether any Joins/InnerJoins exist in this segment so Where/Or/Not/Model PK
		// can qualify struct/map/PK column references with curTableRef and avoid ambiguity.
		hasAnyJoins := false
		for _, st := range seg.builderSteps {
			if st.name == "Joins" || st.name == "InnerJoins" {
				hasAnyJoins = true
				break
			}
		}
		whereColQual := ""
		if hasAnyJoins {
			whereColQual = curTableRef + "."
		}

		// Pass 2: Process builder steps for this segment
		var (
			selectExpr    string
			distinct      bool
			whereTerms    []gormWhereTerm
			joins         []string
			joinedAssocs  []joinedAssocRecord
			groupBy       string
			havingClauses []string
			orders        []string
			limitExpr     string
			hasLimit      bool
			offsetExpr    string
			lockingClause string
			unscoped      bool
			modelPKCond   string
		)

		for _, st := range seg.builderSteps {
			args := st.call.Args
			switch st.name {
			case "G", "WithContext", "Table":
				// already handled
			case "Unscoped":
				unscoped = true
			case "Model":
				// Check if Model(User{ID: 10}) or Model(&User{ID: 10}) has a pre-populated PK
				if len(args) > 0 {
					if comp, ok := isStructLitExpr(args[0]); ok && modelStruct != nil {
						if pkC, pkV := extractStructPKValFromCompLit(modelStruct, comp, extractArg); pkC != "" && pkV != "" {
							modelPKCond = fmt.Sprintf("%s%s = %s", whereColQual, pkC, pkV)
						}
					}
				}
			case "Select":
				sel, _ := parseSelectStepArgs(args, isGeneric, effectiveStruct, proc, dialect, varCtx, extractArg, declareStructField)
				if sel != "" {
					selectExpr = sel
				}
			case "Distinct":
				distinct = true
				if len(args) > 0 {
					sel, _ := parseSelectStepArgs(args, isGeneric, effectiveStruct, proc, dialect, varCtx, extractArg, declareStructField)
					if sel != "" {
						selectExpr = sel
					}
				}
			case "Where":
				if c := buildConditionSQL("AND", false, args, whereColQual, explicitPKCol, effectiveStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
					whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: c})
				}
			case "Or":
				if c := buildConditionSQL("OR", false, args, whereColQual, explicitPKCol, effectiveStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
					whereTerms = append(whereTerms, gormWhereTerm{op: "OR", cond: c})
				}
			case "Not":
				if c := buildConditionSQL("AND", true, args, whereColQual, explicitPKCol, effectiveStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
					whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: c})
				}
			case "Joins", "InnerJoins":
				if len(args) == 0 {
					break
				}
				// Case A: Generics Joins(clause.Has("Company") / clause.LeftJoin.Association(...) / AssociationFrom(...), onCallback)
				if gt := parseGenericJoinTarget(args[0]); gt != nil {
					var assoc *structAssocInfo
					if effectiveStruct != nil {
						assoc = effectiveStruct.Associations[gt.assocName]
					}
					var targetStruct *localStructInfo
					if assoc != nil {
						targetStruct = assoc.TargetStruct
					}
					var onTerms []gormWhereTerm
					var cbSelects []string
					if len(args) >= 2 {
						if fnLit, ok := args[1].(*ast.FuncLit); ok {
							onTerms, cbSelects = extractJoinCallbackConds(fnLit, gt.alias, curTableRef, targetStruct, proc, dialect, varCtx, extractArg, declareStructField)
						}
					}

					if gt.subqueryExpr != nil {
						subSQL, subCols := buildSubquerySQLWithCols(proc, gt.subqueryExpr, dialect, varCtx, extractArg, declareStructField)
						joinSQL := fmt.Sprintf("%s JOIN (%s) AS %s", gt.joinType, subSQL, gt.alias)
						if len(onTerms) > 0 {
							joinSQL += " ON " + formatWhereTerms(onTerms)
						}
						joins = append(joins, joinSQL)
						selCols := cbSelects
						if len(selCols) == 0 {
							selCols = subCols
						}
						joinedAssocs = append(joinedAssocs, joinedAssocRecord{
							assocName:    gt.assocName,
							alias:        gt.alias,
							targetStruct: targetStruct,
							selectedCols: selCols,
						})
					} else {
						targetTable := parser.DefaultGormTableName(gt.assocName)
						fkCol := toSnakeCase(gt.assocName) + "_id"
						refCol := "id"
						isHasOne := false
						if assoc != nil {
							if assoc.TargetTable != "" {
								targetTable = assoc.TargetTable
							}
							if assoc.ForeignKeyCol != "" {
								fkCol = assoc.ForeignKeyCol
							}
							if assoc.ReferencesCol != "" {
								refCol = assoc.ReferencesCol
							}
							isHasOne = assoc.IsHasOne
						}
						var fkCond string
						if isHasOne {
							fkCond = fmt.Sprintf("%s.%s = %s.%s", curTableRef, refCol, gt.alias, fkCol)
						} else {
							fkCond = fmt.Sprintf("%s.%s = %s.%s", curTableRef, fkCol, gt.alias, refCol)
						}
						allOn := []gormWhereTerm{{op: "AND", cond: fkCond}}
						if targetStruct != nil && targetStruct.DeletedAtCol != "" && !unscoped {
							allOn = append(allOn, gormWhereTerm{op: "AND", cond: gt.alias + "." + targetStruct.DeletedAtCol + " IS NULL"})
						}
						allOn = append(allOn, onTerms...)
						joins = append(joins, fmt.Sprintf("%s JOIN %s AS %s ON %s", gt.joinType, targetTable, gt.alias, formatWhereTerms(allOn)))
						joinedAssocs = append(joinedAssocs, joinedAssocRecord{
							assocName:    gt.assocName,
							alias:        gt.alias,
							targetStruct: targetStruct,
							selectedCols: cbSelects,
						})
					}
					break
				}

				// Case B: Traditional string join — check Association Preloading vs raw SQL join
				if jStr, ok := extractSQLStringLit(args[0]); ok {
					trimmedJ := strings.TrimSpace(jStr)
					isAssocJoin := !strings.ContainsAny(trimmedJ, " \t\n\r()=") && trimmedJ != ""
					if isAssocJoin && effectiveStruct != nil && effectiveStruct.Associations[trimmedJ] != nil {
						assoc := effectiveStruct.Associations[trimmedJ]
						joinType := "LEFT"
						if st.name == "InnerJoins" {
							joinType = "INNER"
						}
						alias := trimmedJ
						targetTable := assoc.TargetTable
						if targetTable == "" {
							targetTable = parser.DefaultGormTableName(trimmedJ)
						}
						var fkCond string
						if assoc.IsHasOne {
							fkCond = fmt.Sprintf("%s.%s = %s.%s", curTableRef, assoc.ReferencesCol, alias, assoc.ForeignKeyCol)
						} else {
							fkCond = fmt.Sprintf("%s.%s = %s.%s", curTableRef, assoc.ForeignKeyCol, alias, assoc.ReferencesCol)
						}
						allOn := []gormWhereTerm{{op: "AND", cond: fkCond}}
						if assoc.TargetStruct != nil && assoc.TargetStruct.DeletedAtCol != "" && !unscoped {
							allOn = append(allOn, gormWhereTerm{op: "AND", cond: alias + "." + assoc.TargetStruct.DeletedAtCol + " IS NULL"})
						}
						// Optional condition arg: db.Joins("Company", db.Where(&Company{Alive: true}))
						if len(args) >= 2 {
							condTerms := extractJoinBuilderCondsFromDBExpr(args[1], alias+".", assoc.TargetStruct, proc, dialect, varCtx, extractArg, declareStructField)
							allOn = append(allOn, condTerms...)
						}
						joins = append(joins, fmt.Sprintf("%s JOIN %s AS %s ON %s", joinType, targetTable, alias, formatWhereTerms(allOn)))
						joinedAssocs = append(joinedAssocs, joinedAssocRecord{
							assocName:    trimmedJ,
							alias:        alias,
							targetStruct: assoc.TargetStruct,
						})
					} else {
						joins = append(joins, substitutePlaceholdersSmart(jStr, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil))
					}
				}
			case "Group":
				if len(args) > 0 {
					if g, ok := extractSQLStringLit(args[0]); ok {
						groupBy = strings.TrimSpace(g)
					}
				}
			case "Having":
				if len(args) > 0 {
					if h, ok := extractSQLStringLit(args[0]); ok {
						havingClauses = append(havingClauses, substitutePlaceholdersSmart(h, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil))
					}
				}
			case "Order":
				if len(args) > 0 {
					if o, ok := extractSQLStringLit(args[0]); ok {
						orders = append(orders, strings.TrimSpace(o))
					}
				}
			case "Limit":
				if len(args) > 0 {
					val := strings.TrimSpace(extractArg(args[0]))
					if val == "-1" {
						hasLimit = false
						limitExpr = ""
					} else {
						hasLimit = true
						limitExpr = val
					}
				}
			case "Offset":
				if len(args) > 0 {
					val := strings.TrimSpace(extractArg(args[0]))
					if val == "-1" {
						offsetExpr = ""
					} else {
						offsetExpr = val
					}
				}
			case "Clauses":
				for _, a := range args {
					if lc := parseLockingClause(a); lc != "" {
						lockingClause = lc
					} else if ob := parseOrderByClause(a, varCtx, extractArg); ob != "" {
						orders = append(orders, ob)
					}
				}
			}
		}

		// Handle terminal method specifics
		var (
			intoVars []string
			isInto   bool
		)

		switch last.name {
		case "Scan":
			if hasRow {
				isInto = true
				for _, arg := range last.call.Args {
					intoVars = append(intoVars, extractArg(arg))
				}
			}
		case "First", "Take", "Last":
			if !hasLimit {
				hasLimit = true
				limitExpr = "1"
			}
		case "Pluck":
			if len(last.call.Args) >= 2 {
				if col, ok := extractSQLStringLit(last.call.Args[0]); ok {
					selectExpr = strings.TrimSpace(col)
				}
			}
		case "Count":
			if isGeneric {
				col := "*"
				if len(last.call.Args) >= 2 {
					if s, ok := extractSQLStringLit(last.call.Args[1]); ok && strings.TrimSpace(s) != "" {
						col = strings.TrimSpace(s)
					}
				}
				if distinct && col != "*" {
					if dialect == "postgres" && len(splitTopLevelArgs(col)) > 1 {
						selectExpr = fmt.Sprintf("COUNT(DISTINCT (%s))", col)
					} else {
						selectExpr = fmt.Sprintf("COUNT(DISTINCT %s)", col)
					}
					distinct = false
				} else {
					selectExpr = fmt.Sprintf("COUNT(%s)", col)
				}
				if lhsDestName != "" {
					isInto = true
					intoVars = []string{extractArg(&ast.Ident{Name: lhsDestName})}
				}
			} else {
				if distinct && selectExpr != "" {
					if dialect == "postgres" && len(splitTopLevelArgs(selectExpr)) > 1 {
						selectExpr = fmt.Sprintf("COUNT(DISTINCT (%s))", selectExpr)
					} else {
						selectExpr = fmt.Sprintf("COUNT(DISTINCT %s)", selectExpr)
					}
					distinct = false
				} else {
					selectExpr = "COUNT(*)"
				}
				if len(last.call.Args) >= 1 {
					isInto = true
					intoVars = []string{extractArg(last.call.Args[0])}
				}
			}
		}

		// Determine optional table qualifier prefix when Select uses `alias.*`
		wildcardPrefix := ""
		trimmedSelInit := strings.TrimSpace(selectExpr)
		if strings.HasSuffix(trimmedSelInit, ".*") && !strings.Contains(trimmedSelInit, ",") {
			wildcardPrefix = strings.TrimSuffix(trimmedSelInit, "*")
		}

		// Determine column qualifier when joins or table alias are present
		colQual := wildcardPrefix
		if colQual == "" && (len(joinedAssocs) > 0 || (len(joins) > 0 && tableAlias != "")) {
			colQual = curTableRef + "."
		}

		// Pre-populated PK on Model(User{ID: 10}), local var (`var user = User{ID: 10}; db.First(&user)`), or inline `&User{ID: 10}`
		var pkPreCond string
		if modelPKCond != "" {
			pkPreCond = modelPKCond
		} else if !isGeneric && (last.name == "First" || last.name == "Take" || last.name == "Last" || last.name == "Find") {
			if destName != "" && varCtx != nil {
				if pkVal, exists := varCtx.StructPKInit[destName]; exists && pkVal != "" {
					pkC := explicitPKCol
					if pkC == "" {
						pkC = "id"
					}
					pkPreCond = fmt.Sprintf("%s%s = %s", colQual, pkC, pkVal)
					// Clear after query populates destination
					if segIdx == len(segments)-1 {
						delete(varCtx.StructPKInit, destName)
					}
				}
			} else if destExpr != nil {
				if comp, ok := isStructLitExpr(destExpr); ok && destStruct != nil {
					if pkC, pkV := extractStructPKValFromCompLit(destStruct, comp, extractArg); pkC != "" && pkV != "" {
						pkPreCond = fmt.Sprintf("%s%s = %s", colQual, pkC, pkV)
					}
				}
			}
		}
		if pkPreCond != "" {
			// Prepend pre-populated PK condition so `var user = User{ID: 10}; db.Where("id = ?", 20).First(&user)`
			// produces `WHERE id = 10 AND id = 20` matching GORM!
			whereTerms = append([]gormWhereTerm{{op: "AND", cond: pkPreCond}}, whereTerms...)
		}

		// Apply inline conditions for Traditional First/Take/Last/Find (e.g. First(&acct, "id = ?", id) or Find(&users, []int{1,2,3}))
		if !isGeneric && (last.name == "First" || last.name == "Take" || last.name == "Last" || last.name == "Find") && len(last.call.Args) > 1 {
			if c := buildConditionSQL("AND", false, last.call.Args[1:], colQual, explicitPKCol, effectiveStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, true); c != "" {
				whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: c})
			}
		}

		// Apply gorm.DeletedAt soft-delete filter automatically unless Unscoped() was called
		if effectiveStruct != nil && effectiveStruct.DeletedAtCol != "" && !unscoped {
			delQual := colQual
			if delQual == "" && len(joins) > 0 {
				delQual = curTableRef + "."
			}
			whereTerms = append(whereTerms, gormWhereTerm{op: "AND", cond: delQual + effectiveStruct.DeletedAtCol + " IS NULL"})
		}

		// Ordering for First / Last:
		// - Skip auto-appending orderPKCol when GROUP BY is present and does not reference orderPKCol
		//   (avoids invalid SQL in PostgreSQL 16 and MySQL 8.0 ONLY_FULL_GROUP_BY).
		// - Take NEVER appends PK ordering!
		if (last.name == "First" || last.name == "Last") && orderPKCol != "" {
			skipGroupPKOrder := groupBy != "" && !groupByContainsCol(groupBy, orderPKCol)
			if !skipGroupPKOrder {
				dir := "ASC"
				if last.name == "Last" {
					dir = "DESC"
				}
				ordQual := wildcardPrefix
				if ordQual == "" && (len(joinedAssocs) > 0 || (len(joins) > 0 && tableAlias != "") || (len(orders) > 0 && tableAlias != "")) {
					ordQual = curTableRef + "."
				}
				pkOrderExpr := ordQual + orderPKCol + " " + dir
				if len(orders) == 0 {
					orders = append(orders, pkOrderExpr)
				} else if !trailingOrderMatchesCol(orders[len(orders)-1], orderPKCol) {
					orders = append(orders, pkOrderExpr)
				}
			}
		}

		// Determine SELECT projection, INTO targets, and PostgreSQL RETURN QUERY column specs
		var resultCols []returnColSpec
		if last.name == "Rows" {
			// Cursor query: never SELECT INTO, emit bare SELECT SQL
			isInto = false
			if selectExpr == "" {
				if effectiveStruct != nil && len(effectiveStruct.Fields) > 0 {
					var cols []string
					for _, fi := range effectiveStruct.Fields {
						cols = append(cols, colQual+fi.Column)
					}
					selectExpr = strings.Join(cols, ", ")
				} else {
					selectExpr = "*"
				}
			}
		} else if !hasRow && last.name != "Count" {
			if isRetOrSlice {
				isInto = false
				projStruct := destStruct
				if projStruct == nil {
					projStruct = effectiveStruct
				}
				if trimmedSelInit == "" || trimmedSelInit == "*" || wildcardPrefix != "" {
					if projStruct != nil && len(projStruct.Fields) > 0 {
						var cols []string
						projQual := wildcardPrefix
						if projQual == "" && len(joins) > 0 {
							projQual = curTableRef + "."
						}
						for _, fi := range projStruct.Fields {
							cols = append(cols, projQual+fi.Column)
							resultCols = append(resultCols, returnColSpec{name: fi.Column, sqlType: fi.SQLType})
						}
						for _, ja := range joinedAssocs {
							if len(ja.selectedCols) > 0 {
								for _, sc := range ja.selectedCols {
									cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, sc, ja.alias, sc))
									scType := "TEXT"
									if ja.targetStruct != nil {
										if tfi, ok := ja.targetStruct.FieldByCol[strings.ToLower(sc)]; ok {
											scType = tfi.SQLType
										}
									}
									resultCols = append(resultCols, returnColSpec{name: ja.alias + "__" + sc, sqlType: scType})
								}
							} else if ja.targetStruct != nil {
								for _, tfi := range ja.targetStruct.Fields {
									cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, tfi.Column, ja.alias, tfi.Column))
									resultCols = append(resultCols, returnColSpec{name: ja.alias + "__" + tfi.Column, sqlType: tfi.SQLType})
								}
							}
						}
						selectExpr = strings.Join(cols, ", ")
					} else if trimmedSelInit == "" {
						selectExpr = "*"
					}
				} else {
					// Explicit Select / Distinct / Pluck columns
					explicitCols := splitTopLevelArgs(selectExpr)
					resultCols = inferSelectColReturnSpecs(explicitCols, projStruct, dialect)
				}
			} else if destStruct != nil {
				// Scanning into a local non-return struct variable -> flatten to v_<var>_<Field>
				isInto = true
				if trimmedSelInit == "" || trimmedSelInit == "*" || wildcardPrefix != "" {
					var cols []string
					projQual := wildcardPrefix
					if projQual == "" && len(joins) > 0 {
						projQual = curTableRef + "."
					}
					for _, fi := range destStruct.Fields {
						cols = append(cols, projQual+fi.Column)
						declareStructField(destStruct.VarName, fi)
						intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+fi.GoName)
					}
					for _, ja := range joinedAssocs {
						if len(ja.selectedCols) > 0 && ja.targetStruct != nil {
							for _, sc := range ja.selectedCols {
								if tfi, ok := ja.targetStruct.FieldByCol[strings.ToLower(sc)]; ok {
									cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, tfi.Column, ja.alias, tfi.Column))
									declareStructField(destStruct.VarName+"_"+ja.assocName, tfi)
									intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+ja.assocName+"_"+tfi.GoName)
								}
							}
						} else if ja.targetStruct != nil {
							for _, tfi := range ja.targetStruct.Fields {
								cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, tfi.Column, ja.alias, tfi.Column))
								declareStructField(destStruct.VarName+"_"+ja.assocName, tfi)
								intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+ja.assocName+"_"+tfi.GoName)
							}
						}
					}
					selectExpr = strings.Join(cols, ", ")
				} else {
					cols := splitTopLevelArgs(selectExpr)
					if matchedFields, ok := matchColumnsToStructFields(cols, destStruct); ok {
						for _, fi := range matchedFields {
							declareStructField(destStruct.VarName, fi)
							intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+fi.GoName)
						}
					} else {
						// Fallback: select all struct columns and rebuild selectExpr so column count matches INTO count
						var fallbackCols []string
						for _, fi := range destStruct.Fields {
							fallbackCols = append(fallbackCols, fi.Column)
							declareStructField(destStruct.VarName, fi)
							intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+fi.GoName)
						}
						selectExpr = strings.Join(fallbackCols, ", ")
					}
				}
			} else if destExpr != nil {
				// Scanning into a local scalar variable or parameter pointer
				isInto = true
				intoVars = []string{extractArg(destExpr)}
			}
		}

		if selectExpr == "" {
			selectExpr = "*"
		}

		// Assemble SQL SELECT query
		var sb strings.Builder
		sb.WriteString("SELECT ")
		if distinct {
			sb.WriteString("DISTINCT ")
		}
		sb.WriteString(selectExpr)
		sb.WriteString(" FROM ")
		sb.WriteString(tableName)
		for _, j := range joins {
			sb.WriteString(" ")
			sb.WriteString(strings.TrimSpace(j))
		}
		if len(whereTerms) > 0 {
			sb.WriteString(" WHERE ")
			sb.WriteString(formatWhereTerms(whereTerms))
		}
		if groupBy != "" {
			sb.WriteString(" GROUP BY ")
			sb.WriteString(groupBy)
		}
		if len(havingClauses) > 0 {
			sb.WriteString(" HAVING ")
			sb.WriteString(strings.Join(havingClauses, " AND "))
		}
		if len(orders) > 0 {
			sb.WriteString(" ORDER BY ")
			sb.WriteString(strings.Join(orders, ", "))
		}
		if hasLimit && limitExpr != "" {
			sb.WriteString(" LIMIT ")
			sb.WriteString(limitExpr)
		} else if dialect == "mysql" && offsetExpr != "" {
			sb.WriteString(" LIMIT 18446744073709551615")
		}
		if offsetExpr != "" {
			sb.WriteString(" OFFSET ")
			sb.WriteString(offsetExpr)
		}
		if lockingClause != "" {
			sb.WriteString(" ")
			sb.WriteString(lockingClause)
		}

		finalSQL := normalizeSQL(sb.String(), false)
		finalDest := destName
		if finalDest == "" && isGeneric {
			finalDest = lhsDestName
		}
		if last.name == "Rows" {
			results = append(results, &gormParsedQuery{
				Kind:     gormQueryCursor,
				SQL:      finalSQL,
				IsSelect: true,
				DestName: finalDest,
			})
		} else if isInto {
			results = append(results, &gormParsedQuery{
				Kind:     gormQuerySelectInto,
				SQL:      finalSQL,
				IntoVars: intoVars,
				IsSelect: true,
				DestName: finalDest,
			})
		} else {
			results = append(results, &gormParsedQuery{
				Kind:       gormQuerySelectResult,
				SQL:        finalSQL,
				IsSelect:   true,
				DestName:   finalDest,
				ResultCols: resultCols,
			})
		}
	}

	return results
}

func groupByContainsCol(groupBy string, col string) bool {
	if groupBy == "" || col == "" {
		return false
	}
	for _, part := range splitTopLevelArgs(groupBy) {
		p := strings.TrimSpace(part)
		if dot := strings.LastIndexByte(p, '.'); dot != -1 && !strings.ContainsAny(p[dot+1:], "() ") {
			p = p[dot+1:]
		}
		p = strings.Trim(p, "`\"")
		if strings.EqualFold(p, col) {
			return true
		}
	}
	return false
}

func isValidSQLIdentName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 && !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
			return false
		}
		if !isIdentByte(c) {
			return false
		}
	}
	return true
}

func inferSelectColReturnSpecs(cols []string, projStruct *localStructInfo, dialect string) []returnColSpec {
	var specs []returnColSpec
	seenNames := make(map[string]int)
	for i, c := range cols {
		trimmed := strings.TrimSpace(c)
		alias := extractColumnAliasOrName(trimmed)
		if !isValidSQLIdentName(alias) {
			alias = fmt.Sprintf("col_%d", i+1)
		}
		lowerAlias := strings.ToLower(alias)
		sqlType := "TEXT"
		if projStruct != nil {
			if fi, ok := projStruct.FieldByCol[lowerAlias]; ok {
				sqlType = fi.SQLType
			}
		}
		if sqlType == "TEXT" {
			upperExpr := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(upperExpr, "COUNT("):
				sqlType = "BIGINT"
			case strings.HasPrefix(upperExpr, "SUM("), strings.HasPrefix(upperExpr, "AVG("):
				if dialect == "postgres" {
					sqlType = "NUMERIC"
				} else {
					sqlType = "DOUBLE"
				}
			case strings.HasPrefix(upperExpr, "COALESCE("):
				if open := strings.IndexByte(trimmed, '('); open != -1 {
					if closeIdx := findMatchingParen(trimmed, open); closeIdx != -1 {
						cArgs := splitTopLevelArgs(trimmed[open+1 : closeIdx])
						if len(cArgs) > 0 && projStruct != nil {
							firstCol := strings.ToLower(extractColumnAliasOrName(cArgs[0]))
							if fi, ok := projStruct.FieldByCol[firstCol]; ok {
								sqlType = fi.SQLType
							}
						}
					}
				}
			}
		}
		if cnt := seenNames[lowerAlias]; cnt > 0 {
			seenNames[lowerAlias] = cnt + 1
			alias = fmt.Sprintf("%s_%d", alias, cnt+1)
		} else {
			seenNames[lowerAlias] = 1
		}
		specs = append(specs, returnColSpec{name: alias, sqlType: sqlType})
	}
	return specs
}

// findOverwrittenReturnQueries inspects blocks in body and identifies query expressions writing
// into a returned slice variable (e.g. `db.Find(&users)`) that are unconditionally overwritten
// by a subsequent query writing into the same returned slice variable before any return in the same block.
func findOverwrittenReturnQueries(body *ast.BlockStmt, varCtx *procVarContext) map[ast.Expr]bool {
	overwritten := make(map[ast.Expr]bool)
	if body == nil || varCtx == nil {
		return overwritten
	}

	extractReturnSliceWrite := func(stmt ast.Stmt) (expr ast.Expr, destVar string) {
		checkExpr := func(e ast.Expr, lhsName string) (ast.Expr, string) {
			steps, isGen, ok := collectGormChainSteps(e)
			if !ok || len(steps) == 0 {
				return nil, ""
			}
			last := steps[len(steps)-1]
			switch last.name {
			case "Find", "Scan", "Pluck":
				var target string
				if isGen && last.name == "Find" {
					target = lhsName
				} else if isGen && last.name == "Scan" && len(last.call.Args) >= 2 {
					target = resolveDestIdentName(last.call.Args[1])
				} else if !isGen && last.name == "Pluck" && len(last.call.Args) >= 2 {
					target = resolveDestIdentName(last.call.Args[1])
				} else if !isGen && len(last.call.Args) >= 1 {
					target = resolveDestIdentName(last.call.Args[0])
				}
				if target != "" && varCtx.ReturnVarNames[target] && varCtx.SliceVars[target] {
					return e, target
				}
			}
			return nil, ""
		}

		switch s := stmt.(type) {
		case *ast.ExprStmt:
			return checkExpr(s.X, "")
		case *ast.AssignStmt:
			if len(s.Rhs) == 1 {
				lhsName := ""
				if len(s.Lhs) > 0 {
					if id, ok := s.Lhs[0].(*ast.Ident); ok && id.Name != "_" && id.Name != "err" {
						lhsName = id.Name
					}
				}
				return checkExpr(s.Rhs[0], lhsName)
			}
		case *ast.IfStmt:
			if s.Init != nil {
				if as, ok := s.Init.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
					lhsName := ""
					if len(as.Lhs) > 0 {
						if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name != "_" && id.Name != "err" {
							lhsName = id.Name
						}
					}
					return checkExpr(as.Rhs[0], lhsName)
				}
			}
		}
		return nil, ""
	}

	var walkBlock func(blk *ast.BlockStmt)
	walkBlock = func(blk *ast.BlockStmt) {
		if blk == nil {
			return
		}
		// Track the pending unreturned write per slice var; reset on ReturnStmt
		pending := make(map[string]ast.Expr)
		for _, stmt := range blk.List {
			switch st := stmt.(type) {
			case *ast.ReturnStmt:
				clear(pending)
			case *ast.BlockStmt:
				walkBlock(st)
			case *ast.IfStmt:
				if expr, dest := extractReturnSliceWrite(st); expr != nil {
					if prev, exists := pending[dest]; exists {
						overwritten[prev] = true
					}
					pending[dest] = expr
				}
				walkBlock(st.Body)
				if eb, ok := st.Else.(*ast.BlockStmt); ok {
					walkBlock(eb)
				}
			case *ast.ForStmt:
				walkBlock(st.Body)
			case *ast.SwitchStmt:
				for _, cc := range st.Body.List {
					if clauseStmt, ok := cc.(*ast.CaseClause); ok {
						walkBlock(&ast.BlockStmt{List: clauseStmt.Body})
					}
				}
			default:
				if expr, dest := extractReturnSliceWrite(st); expr != nil {
					if prev, exists := pending[dest]; exists {
						overwritten[prev] = true
					}
					pending[dest] = expr
				}
				// Also walk Transaction closures
				if es, ok := st.(*ast.ExprStmt); ok {
					if call, ok := es.X.(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Transaction" && len(call.Args) > 0 {
							if lit, ok := call.Args[0].(*ast.FuncLit); ok {
								walkBlock(lit.Body)
							}
						}
					}
				}
			}
		}
	}

	walkBlock(body)
	return overwritten
}

func trailingOrderMatchesCol(orderExpr string, col string) bool {
	parts := splitTopLevelArgs(orderExpr)
	if len(parts) == 0 {
		return false
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	fields := strings.Fields(last)
	if len(fields) == 0 {
		return false
	}
	colPart := strings.Trim(fields[0], "`\"")
	if dot := strings.LastIndexByte(colPart, '.'); dot != -1 {
		colPart = colPart[dot+1:]
	}
	return strings.EqualFold(colPart, col)
}

// extractRowsNextVar checks if a ForStmt condition is `<rowsVar>.Next()` and returns `rowsVar`.
func extractRowsNextVar(cond ast.Expr) string {
	call, ok := cond.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Next" {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// isRowsScanOrCloseStmt checks if stmt is `<rowsVar>.Scan(...)`, `if err := <rowsVar>.Scan(...); ...`,
// `db.ScanRows(<rowsVar>, &dest)`, or `<rowsVar>.Close()`, returning the scanned target expressions and whether the stmt should be skipped from loop body emission.
func extractRowsScanStmt(
	stmt ast.Stmt,
	rowsVar string,
	cursorSQL string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) (scanVars []string, matched bool) {
	extractCall := func(expr ast.Expr) ([]string, bool) {
		if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
			expr = sel.X
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return nil, false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		if xId, ok := sel.X.(*ast.Ident); ok && xId.Name == rowsVar && sel.Sel.Name == "Scan" {
			var vars []string
			for _, a := range call.Args {
				vars = append(vars, extractArg(a))
			}
			return vars, true
		}
		if sel.Sel.Name == "ScanRows" && len(call.Args) >= 2 {
			if arg0Id, ok := call.Args[0].(*ast.Ident); ok && arg0Id.Name == rowsVar {
				destName := resolveDestIdentName(call.Args[1])
				if destName != "" && varCtx != nil && varCtx.LocalStructs[destName] != nil {
					ls := varCtx.LocalStructs[destName]
					cols := splitSelectTopLevelColumns(cursorSQL)
					fields, ok := matchColumnsToStructFields(cols, ls)
					if !ok {
						fields = ls.Fields
					}
					var vars []string
					for _, fi := range fields {
						declareStructField(destName, fi)
						vars = append(vars, "v_"+destName+"_"+fi.GoName)
					}
					return vars, true
				}
			}
		}
		return nil, false
	}

	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return extractCall(s.X)
	case *ast.AssignStmt:
		if len(s.Rhs) == 1 {
			return extractCall(s.Rhs[0])
		}
	case *ast.IfStmt:
		if s.Init != nil {
			if as, ok := s.Init.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
				if vars, ok := extractCall(as.Rhs[0]); ok {
					return vars, true
				}
			}
		}
	}
	return nil, false
}

// emitMySQLSelectIntoQuery emits a MySQL SELECT ... INTO statement from a normalized query string and target vars.
func emitMySQLSelectIntoQuery(bodyBuf *bytes.Buffer, query string, outs []string, isMultiline bool) {
	idxFrom := findTopLevelFrom(query)
	if idxFrom == -1 {
		selectPart := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		if isMultiline {
			bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s;\n", selectPart, strings.Join(outs, ", ")))
		} else {
			bodyBuf.WriteString(fmt.Sprintf("%s INTO %s;\n", selectPart, strings.Join(outs, ", ")))
		}
		return
	}
	selectPart := strings.TrimSpace(query[:idxFrom])
	fromPart := strings.TrimSpace(query[idxFrom:])
	if isMultiline {
		bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s\n%s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	} else {
		bodyBuf.WriteString(fmt.Sprintf("%s INTO %s %s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	}
}

// emitPostgresSelectIntoQuery emits a PL/pgSQL SELECT ... INTO wrapped in a sub-block that
// preserves target variables' prior values when 0 rows are returned (matching Go and MySQL semantics).
func emitPostgresSelectIntoQuery(bodyBuf *bytes.Buffer, query string, outs []string, isMultiline bool, rowsAffectedVar ...string) {
	raVar := ""
	if len(rowsAffectedVar) > 0 {
		raVar = rowsAffectedVar[0]
	}
	idxFrom := findTopLevelFrom(query)
	var selectPart, fromPart string
	if idxFrom == -1 {
		selectPart = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		fromPart = ""
	} else {
		selectPart = strings.TrimSpace(query[:idxFrom])
		fromPart = strings.TrimSpace(query[idxFrom:])
		if strings.EqualFold(strings.TrimSuffix(fromPart, ";"), "FROM dual") {
			fromPart = ""
		}
	}

	if len(outs) == 0 {
		if fromPart == "" {
			bodyBuf.WriteString(fmt.Sprintf("%s;\n", selectPart))
		} else if isMultiline {
			bodyBuf.WriteString(fmt.Sprintf("%s\n%s;\n", selectPart, fromPart))
		} else {
			bodyBuf.WriteString(fmt.Sprintf("%s %s;\n", selectPart, fromPart))
		}
		if raVar != "" {
			bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", raVar))
		}
		return
	}

	var selectStmt string
	if fromPart == "" {
		if isMultiline {
			selectStmt = fmt.Sprintf("%s\nINTO %s;", selectPart, strings.Join(outs, ", "))
		} else {
			selectStmt = fmt.Sprintf("%s INTO %s;", selectPart, strings.Join(outs, ", "))
		}
	} else if isMultiline {
		selectStmt = fmt.Sprintf("%s\nINTO %s\n%s;", selectPart, strings.Join(outs, ", "), fromPart)
	} else {
		selectStmt = fmt.Sprintf("%s INTO %s %s;", selectPart, strings.Join(outs, ", "), fromPart)
	}

	bodyBuf.WriteString("DECLARE\n")
	for i, outVar := range outs {
		bodyBuf.WriteString(fmt.Sprintf("\t_prev_%d %s%%TYPE := %s;\n", i, outVar, outVar))
	}
	bodyBuf.WriteString("BEGIN\n")
	for _, line := range strings.Split(selectStmt, "\n") {
		bodyBuf.WriteString("\t" + line + "\n")
	}
	if raVar != "" {
		bodyBuf.WriteString(fmt.Sprintf("\tGET DIAGNOSTICS %s = ROW_COUNT;\n", raVar))
	}
	bodyBuf.WriteString("\tIF NOT FOUND THEN\n")
	for i, outVar := range outs {
		bodyBuf.WriteString(fmt.Sprintf("\t\t%s := _prev_%d;\n", outVar, i))
	}
	bodyBuf.WriteString("\tEND IF;\n")
	bodyBuf.WriteString("END;\n")
}
