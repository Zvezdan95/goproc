package transpiler

import (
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
	IsTimeField  bool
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

func (info *localStructInfo) addField(fi structFieldInfo) {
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
	StructFieldInit             map[string]map[string]string
	StructPKKnownNonZero        map[string]bool
	ReferencedStructFields      map[string]bool
	MultiReturnSlots            []multiReturnSlot
	HasMultiReturnSlice         bool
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

func toSnakeCase(name string) string {
	if name == "" {
		return ""
	}
	var out strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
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

func unwrapTypePointers(t types.Type) types.Type {
	for {
		ptr, ok := t.(*types.Pointer)
		if !ok {
			return t
		}
		t = ptr.Elem()
	}
}

func unwrapTypePointersAndSlices(t types.Type) types.Type {
	for {
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
			continue
		}
		if sl, ok := t.(*types.Slice); ok {
			t = sl.Elem()
			continue
		}
		return t
	}
}

func isGormDeletedAtType(t types.Type) bool {
	if t == nil {
		return false
	}
	named, ok := unwrapTypePointers(t).(*types.Named)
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
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkgId, ok := sel.X.(*ast.Ident)
	return ok && pkgId.Name == "gorm" && sel.Sel.Name == "DeletedAt"
}

func isExcludedNonModelStruct(t types.Type) bool {
	if t == nil {
		return true
	}
	named, ok := unwrapTypePointers(t).(*types.Named)
	if !ok || named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	pkgPath := named.Obj().Pkg().Path()
	if pkgPath == "time" || pkgPath == "database/sql" || pkgPath == "gorm.io/gorm/clause" {
		return true
	}
	return pkgPath == "gorm.io/gorm" && named.Obj().Name() != "Model"
}

func isAssociationFieldType(t types.Type) bool {
	if t == nil {
		return false
	}
	unwrapped := unwrapTypePointersAndSlices(t)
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
	named, ok := t.(*types.Named)
	if !ok || named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "database/sql" && strings.HasPrefix(named.Obj().Name(), "Null")
}

type astFieldTypeInfo struct {
	sqlType string
	isPtr   bool
}

func astStructFieldTypeMap(st *ast.StructType, dialect string) map[string]astFieldTypeInfo {
	res := make(map[string]astFieldTypeInfo)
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
			res[name.Name] = astFieldTypeInfo{sqlType: sqlTyp, isPtr: isPtr}
		}
	}
	return res
}

func findASTStructInFile(f *ast.File, typeName string) *ast.StructType {
	if f == nil || typeName == "" {
		return nil
	}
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
	return nil
}

func findASTStructDecl(proc *parser.Procedure, typeName string, named *types.Named) *ast.StructType {
	if proc == nil {
		return nil
	}
	if proc.Program != nil && proc.Program.StructDecls != nil && named != nil {
		if st, ok := proc.Program.StructDecls[named]; ok && st != nil {
			return st
		}
	}
	if st := findASTStructInFile(proc.File, typeName); st != nil {
		return st
	}
	if proc.Pkg != nil {
		for _, f := range proc.Pkg.Syntax {
			if st := findASTStructInFile(f, typeName); st != nil {
				return st
			}
		}
	}
	return nil
}

func findASTTableNameInFile(f *ast.File, typeName string) string {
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
		id, ok := recvType.(*ast.Ident)
		if !ok || id.Name != typeName {
			continue
		}
		for _, st := range fd.Body.List {
			ret, ok := st.(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				continue
			}
			if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if unq, err := strconv.Unquote(lit.Value); err == nil && unq != "" {
					return unq
				}
			}
		}
	}
	return ""
}

func findASTTableNameMethod(proc *parser.Procedure, typeName string) string {
	if proc == nil || typeName == "" {
		return ""
	}
	if tbl := findASTTableNameInFile(proc.File, typeName); tbl != "" {
		return tbl
	}
	if proc.Pkg != nil {
		for _, f := range proc.Pkg.Syntax {
			if tbl := findASTTableNameInFile(f, typeName); tbl != "" {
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

type pendingStructAssoc struct {
	fieldName  string
	fieldType  types.Type
	foreignKey string
	references string
}

func buildLocalStructInfoFromTypes(proc *parser.Procedure, varName string, t types.Type, dialect string) *localStructInfo {
	return buildLocalStructInfoFromTypesWithSeen(proc, varName, t, dialect, make(map[*types.Named]bool))
}

func buildLocalStructInfoFromTypesWithSeen(proc *parser.Procedure, varName string, t types.Type, dialect string, seen map[*types.Named]bool) *localStructInfo {
	if t == nil || isExcludedNonModelStruct(t) {
		return nil
	}
	unwrapped := unwrapTypePointersAndSlices(t)
	if isExcludedNonModelStruct(unwrapped) {
		return nil
	}
	st, ok := unwrapped.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var named *types.Named
	typeName, tableName := "", ""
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

	info := &localStructInfo{
		VarName:      varName,
		TypeName:     typeName,
		TableName:    tableName,
		FieldByGo:    make(map[string]structFieldInfo),
		FieldByCol:   make(map[string]structFieldInfo),
		Associations: make(map[string]*structAssocInfo),
		NamedType:    named,
	}

	d := newSQLDialect(dialect)
	astTypes := astStructFieldTypeMap(findASTStructDecl(proc, typeName, named), dialect)
	var pendingAssocs []pendingStructAssoc
	collectTypedStructFields(proc, d, st, astTypes, info, &pendingAssocs)
	resolveTypedStructAssocs(proc, dialect, info, typeName, pendingAssocs, seen)

	if len(info.Fields) == 0 && len(info.Associations) == 0 {
		return nil
	}
	return info
}

func collectTypedStructFields(
	proc *parser.Procedure,
	d sqlDialect,
	s *types.Struct,
	aMap map[string]astFieldTypeInfo,
	info *localStructInfo,
	pendingAssocs *[]pendingStructAssoc,
) {
	for i := 0; i < s.NumFields(); i++ {
		f := s.Field(i)
		if !f.Exported() {
			continue
		}
		col, ignore, isPK, fkTag, refTag := parseGormTagFull(s.Tag(i))
		if ignore {
			continue
		}
		if f.Embedded() && tryCollectEmbeddedStruct(proc, d, f.Type(), info, pendingAssocs) {
			continue
		}
		if isAssociationFieldType(f.Type()) {
			*pendingAssocs = append(*pendingAssocs, pendingStructAssoc{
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
		} else {
			sqlType = d.typeForGoType(f.Type(), f.Name())
		}
		info.addField(structFieldInfo{
			GoName:       f.Name(),
			Column:       col,
			SQLType:      sqlType,
			IsPointer:    isPtr,
			IsPrimaryKey: isPK,
			IsDeletedAt:  isDelAt,
			IsTimeField:  isTimeStructType(f.Type()),
		})
	}
}

func tryCollectEmbeddedStruct(
	proc *parser.Procedure,
	d sqlDialect,
	ft types.Type,
	info *localStructInfo,
	pendingAssocs *[]pendingStructAssoc,
) bool {
	ft = unwrapTypePointers(ft)
	embSt, ok := ft.Underlying().(*types.Struct)
	if !ok || isExcludedNonModelStruct(ft) {
		return false
	}
	var embNamed *types.Named
	embName := ""
	if n, ok := ft.(*types.Named); ok && n != nil && n.Obj() != nil {
		embNamed = n
		embName = n.Obj().Name()
	}
	embAstMap := astStructFieldTypeMap(findASTStructDecl(proc, embName, embNamed), d.name())
	collectTypedStructFields(proc, d, embSt, embAstMap, info, pendingAssocs)
	return true
}

func resolveTypedStructAssocs(
	proc *parser.Procedure,
	dialect string,
	info *localStructInfo,
	typeName string,
	pendingAssocs []pendingStructAssoc,
	seen map[*types.Named]bool,
) {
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
		resolveAssocFKAndRef(assoc, pa, info, targetStruct, typeName, parentPK, targetPK)
		info.Associations[pa.fieldName] = assoc
	}
}

func resolveAssocFKAndRef(
	assoc *structAssocInfo,
	pa pendingStructAssoc,
	info *localStructInfo,
	targetStruct *localStructInfo,
	typeName, parentPK, targetPK string,
) {
	if pa.foreignKey != "" {
		assignExplicitAssocFK(assoc, pa.foreignKey, info, targetStruct, parentPK, targetPK)
	} else if fi, ok := info.FieldByGo[pa.fieldName+"ID"]; ok {
		assoc.ForeignKeyCol = fi.Column
		assoc.ReferencesCol = targetPK
	} else if targetStruct != nil && typeName != "" {
		if fi, ok := targetStruct.FieldByGo[typeName+"ID"]; ok {
			assoc.ForeignKeyCol = fi.Column
			assoc.ReferencesCol = parentPK
			assoc.IsHasOne = true
		} else {
			assoc.ForeignKeyCol = toSnakeCase(pa.fieldName) + "_id"
			assoc.ReferencesCol = targetPK
		}
	} else {
		assoc.ForeignKeyCol = toSnakeCase(pa.fieldName) + "_id"
		assoc.ReferencesCol = targetPK
	}

	if pa.references == "" {
		return
	}
	refStruct := targetStruct
	if assoc.IsHasOne {
		refStruct = info
	}
	assoc.ReferencesCol = resolveStructFieldColOrSnake(refStruct, pa.references)
}

func assignExplicitAssocFK(assoc *structAssocInfo, fk string, info, targetStruct *localStructInfo, parentPK, targetPK string) {
	if col, ok := lookupStructFieldCol(info, fk); ok {
		assoc.ForeignKeyCol = col
		assoc.ReferencesCol = targetPK
		return
	}
	if col, ok := lookupStructFieldCol(targetStruct, fk); ok {
		assoc.ForeignKeyCol = col
		assoc.ReferencesCol = parentPK
		assoc.IsHasOne = true
		return
	}
	assoc.ForeignKeyCol = toSnakeCase(fk)
	assoc.ReferencesCol = targetPK
}

func lookupStructFieldCol(ls *localStructInfo, key string) (string, bool) {
	if ls == nil {
		return "", false
	}
	if fi, ok := ls.FieldByGo[key]; ok {
		return fi.Column, true
	}
	if fi, ok := ls.FieldByCol[strings.ToLower(key)]; ok {
		return fi.Column, true
	}
	return "", false
}

func resolveStructFieldColOrSnake(ls *localStructInfo, key string) string {
	if col, ok := lookupStructFieldCol(ls, key); ok {
		return col
	}
	return toSnakeCase(key)
}

func buildLocalStructInfoFromAST(proc *parser.Procedure, varName string, typeExpr ast.Expr, dialect string) *localStructInfo {
	st, typeName, typedInfo := resolveASTStructType(proc, varName, typeExpr, dialect)
	if typedInfo != nil {
		return typedInfo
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
	d := newSQLDialect(dialect)

	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			addEmbeddedGormModelFieldsIfMatched(field.Type, info, d)
			continue
		}
		addASTStructFieldEntries(field, info, dialect)
	}
	if len(info.Fields) == 0 {
		return nil
	}
	return info
}

func resolveASTStructType(proc *parser.Procedure, varName string, typeExpr ast.Expr, dialect string) (*ast.StructType, string, *localStructInfo) {
	if typeExpr == nil {
		return nil, "", nil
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
	if st, ok := typeExpr.(*ast.StructType); ok {
		return st, "", nil
	}
	var typeName string
	switch te := typeExpr.(type) {
	case *ast.Ident:
		typeName = te.Name
	case *ast.SelectorExpr:
		typeName = te.Sel.Name
	default:
		return nil, "", nil
	}
	if proc != nil && proc.Program != nil {
		for _, named := range proc.Program.NamedTypes {
			if named.Obj() != nil && named.Obj().Name() == typeName {
				if info := buildLocalStructInfoFromTypes(proc, varName, named, dialect); info != nil {
					return nil, typeName, info
				}
			}
		}
	}
	return findASTStructDecl(proc, typeName, nil), typeName, nil
}

func addEmbeddedGormModelFieldsIfMatched(fieldType ast.Expr, info *localStructInfo, d sqlDialect) {
	sel, ok := fieldType.(*ast.SelectorExpr)
	if !ok {
		return
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok || pkgId.Name != "gorm" || sel.Sel.Name != "Model" {
		return
	}
	tsType := d.gormModelTimestampType()
	info.addField(structFieldInfo{GoName: "ID", Column: "id", SQLType: "BIGINT", IsPrimaryKey: true})
	info.addField(structFieldInfo{GoName: "CreatedAt", Column: "created_at", SQLType: tsType, IsTimeField: true})
	info.addField(structFieldInfo{GoName: "UpdatedAt", Column: "updated_at", SQLType: tsType, IsTimeField: true})
	info.addField(structFieldInfo{GoName: "DeletedAt", Column: "deleted_at", SQLType: tsType, IsPointer: true, IsDeletedAt: true})
}

func addASTStructFieldEntries(field *ast.Field, info *localStructInfo, dialect string) {
	rawTag := ""
	if field.Tag != nil {
		if unq, err := strconv.Unquote(field.Tag.Value); err == nil {
			rawTag = unq
		}
	}
	colTag, ignore, isPK, _, _ := parseGormTagFull(rawTag)
	if ignore {
		return
	}
	isDelAt := isGormDeletedAtAST(field.Type)
	isTime := isTimeStructAST(field.Type)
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
		info.addField(structFieldInfo{
			GoName:       name.Name,
			Column:       col,
			SQLType:      sqlTyp,
			IsPointer:    isPtr,
			IsPrimaryKey: isPK,
			IsDeletedAt:  isDelAt,
			IsTimeField:  isTime,
		})
	}
}

func collectProcVarContext(proc *parser.Procedure, fn *ast.FuncDecl, analysis *CallGraphAnalyzer, dialect string) *procVarContext {
	c := &procVarContextCollector{
		proc:     proc,
		fn:       fn,
		analysis: analysis,
		dialect:  dialect,
		ctx: &procVarContext{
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
			StructFieldInit:             make(map[string]map[string]string),
			StructPKKnownNonZero:        make(map[string]bool),
			ReferencedStructFields:      make(map[string]bool),
		},
	}
	c.collectReturnInfo()
	c.collectTypedVars()
	if fn != nil && fn.Body != nil {
		c.collectBodyDecls()
		c.collectRowsAffectedAndFieldRefs()
	}
	return c.ctx
}

type procVarContextCollector struct {
	proc     *parser.Procedure
	fn       *ast.FuncDecl
	analysis *CallGraphAnalyzer
	dialect  string
	ctx      *procVarContext
}

func (c *procVarContextCollector) collectReturnInfo() {
	multiSlots, hasMultiSlice := analyzeMultiReturnSlots(c.proc, c.fn, c.dialect)
	if len(multiSlots) >= 2 {
		c.ctx.MultiReturnSlots = multiSlots
		c.ctx.HasMultiReturnSlice = hasMultiSlice
		c.collectMultiReturnVars(multiSlots)
		return
	}
	if c.analysis != nil && c.analysis.ReturnsResult {
		c.ctx.ReturnVarNames["res"] = true
		c.collectSingleReturnVarNames()
	}
	c.collectSingleReturnStruct()
}

func (c *procVarContextCollector) collectMultiReturnVars(multiSlots []multiReturnSlot) {
	if c.fn == nil || c.fn.Body == nil {
		return
	}
	ast.Inspect(c.fn.Body, func(n ast.Node) bool {
		if _, isFuncLit := n.(*ast.FuncLit); isFuncLit {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) < len(multiSlots) || isErrorOnlyMultiReturn(ret, len(multiSlots)) {
			return true
		}
		for k, sl := range multiSlots {
			id, isId := ret.Results[k].(*ast.Ident)
			if !isId || id.Name == "nil" || id.Name == "err" || id.Name == "true" || id.Name == "false" {
				continue
			}
			switch sl.Kind {
			case multiSlotSliceStruct, multiSlotSliceScalar:
				c.ctx.ReturnVarNames[id.Name] = true
				c.ctx.SliceVars[id.Name] = true
			case multiSlotStruct:
				if sl.StructInfo != nil && c.ctx.LocalStructs[id.Name] == nil {
					copied := *sl.StructInfo
					copied.VarName = id.Name
					c.ctx.LocalStructs[id.Name] = &copied
				}
			}
		}
		return true
	})
}

func (c *procVarContextCollector) collectSingleReturnVarNames() {
	if c.fn == nil || c.fn.Body == nil {
		return
	}
	ast.Inspect(c.fn.Body, func(n ast.Node) bool {
		if _, isFuncLit := n.(*ast.FuncLit); isFuncLit {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
			if id, ok := ret.Results[0].(*ast.Ident); ok && id.Name != "nil" && id.Name != "err" && id.Name != "true" && id.Name != "false" {
				c.ctx.ReturnVarNames[id.Name] = true
			}
		}
		return true
	})
}

func (c *procVarContextCollector) collectSingleReturnStruct() {
	if c.proc != nil && c.proc.Type != nil && c.proc.Type.Results() != nil {
		results := c.proc.Type.Results()
		for i := 0; i < results.Len(); i++ {
			rt := results.At(i).Type()
			if rt.String() == "error" {
				continue
			}
			if info := buildLocalStructInfoFromTypes(c.proc, "res", rt, c.dialect); info != nil {
				c.ctx.ReturnStruct = info
				return
			}
		}
		return
	}
	if c.fn == nil || c.fn.Type == nil || c.fn.Type.Results == nil {
		return
	}
	for _, field := range c.fn.Type.Results.List {
		te := field.Type
		if arr, ok := te.(*ast.ArrayType); ok {
			te = arr.Elt
		}
		if info := buildLocalStructInfoFromAST(c.proc, "res", te, c.dialect); info != nil {
			c.ctx.ReturnStruct = info
			return
		}
	}
}

func (c *procVarContextCollector) collectTypedVars() {
	if c.proc == nil {
		return
	}
	registerVarType := func(varName string, t types.Type) {
		if t == nil || isSkippedLocalVarName(varName) {
			return
		}
		if _, isSlice := t.Underlying().(*types.Slice); isSlice {
			c.ctx.SliceVars[varName] = true
			return
		}
		if _, isMap := t.Underlying().(*types.Map); isMap {
			c.ctx.MapDestVars[varName] = true
			return
		}
		if c.ctx.ReturnVarNames[varName] || c.ctx.LocalStructs[varName] != nil {
			return
		}
		if info := buildLocalStructInfoFromTypes(c.proc, varName, t, c.dialect); info != nil {
			c.ctx.LocalStructs[varName] = info
		}
	}
	for varName, t := range c.proc.InlinedVarTypes {
		registerVarType(varName, t)
	}
	for varName, t := range c.proc.LocalVarTypes {
		registerVarType(varName, t)
	}
}

func isSkippedLocalVarName(name string) bool {
	return name == "_" || name == "err" || name == "tx" || name == "ctx"
}

func (c *procVarContextCollector) collectBodyDecls() {
	ast.Inspect(c.fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GenDecl:
			if node.Tok == token.VAR {
				c.collectGenDeclVars(node)
			}
		case *ast.AssignStmt:
			c.collectAssignVars(node)
		}
		return true
	})
}

func (c *procVarContextCollector) collectGenDeclVars(node *ast.GenDecl) {
	for _, spec := range node.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for idx, name := range vs.Names {
			if isSkippedLocalVarName(name.Name) {
				continue
			}
			c.classifyValueSpecEntry(name.Name, vs.Type, idx, vs.Values)
		}
	}
}

func (c *procVarContextCollector) classifyValueSpecEntry(varName string, typeExpr ast.Expr, idx int, values []ast.Expr) {
	if _, isArr := typeExpr.(*ast.ArrayType); isArr {
		c.ctx.SliceVars[varName] = true
		if idx < len(values) {
			if comp, ok := isSliceLitExpr(values[idx], nil); ok {
				c.ctx.LocalSliceLits[varName] = comp
			}
		}
		return
	}
	if _, isMap := typeExpr.(*ast.MapType); isMap {
		c.ctx.MapDestVars[varName] = true
		return
	}
	if idx < len(values) && c.classifyInitValue(varName, values[idx]) {
		return
	}
	if c.ctx.ReturnVarNames[varName] || c.ctx.LocalStructs[varName] != nil {
		return
	}
	if typeExpr == nil && idx < len(values) {
		if comp, ok := unwrapAddrExpr(values[idx]).(*ast.CompositeLit); ok {
			typeExpr = comp.Type
		}
	}
	if info := buildLocalStructInfoFromAST(c.proc, varName, typeExpr, c.dialect); info != nil {
		c.ctx.LocalStructs[varName] = info
	}
}

func (c *procVarContextCollector) classifyInitValue(varName string, val ast.Expr) bool {
	if comp, ok := isSliceLitExpr(val, nil); ok {
		c.ctx.SliceVars[varName] = true
		c.ctx.LocalSliceLits[varName] = comp
		return true
	}
	if _, ok := isMapLitExpr(val); ok {
		c.ctx.MapDestVars[varName] = true
		return true
	}
	if isNonTerminalGormBuilderExpr(val) {
		c.ctx.SubqueryVars[varName] = val
		return true
	}
	if isGormDBResultCallExpr(val) {
		c.ctx.GormResultVars[varName] = true
		return true
	}
	if isGormRowsCallExpr(val) {
		c.ctx.CursorVars[varName] = true
		return true
	}
	return false
}

func (c *procVarContextCollector) collectAssignVars(node *ast.AssignStmt) {
	if len(node.Lhs) >= 1 && len(node.Rhs) == 1 {
		if id, ok := node.Lhs[0].(*ast.Ident); ok && !isSkippedLocalVarName(id.Name) {
			c.classifySingleRhsAssign(id.Name, node.Rhs[0])
		}
	}
	if node.Tok != token.DEFINE {
		return
	}
	for i, lhs := range node.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || isSkippedLocalVarName(id.Name) || i >= len(node.Rhs) {
			continue
		}
		rhs := node.Rhs[i]
		if comp, ok := isSliceLitExpr(rhs, nil); ok {
			c.ctx.SliceVars[id.Name] = true
			c.ctx.LocalSliceLits[id.Name] = comp
			continue
		}
		if _, ok := isMapLitExpr(rhs); ok {
			c.ctx.MapDestVars[id.Name] = true
			continue
		}
		if c.ctx.ReturnVarNames[id.Name] || c.ctx.LocalStructs[id.Name] != nil || c.ctx.GormResultVars[id.Name] || c.ctx.SubqueryVars[id.Name] != nil || c.ctx.CursorVars[id.Name] {
			continue
		}
		if comp, ok := unwrapAddrExpr(rhs).(*ast.CompositeLit); ok {
			if info := buildLocalStructInfoFromAST(c.proc, id.Name, comp.Type, c.dialect); info != nil {
				c.ctx.LocalStructs[id.Name] = info
			}
		}
	}
}

func (c *procVarContextCollector) classifySingleRhsAssign(varName string, rhs ast.Expr) {
	if isGormRowsCallExpr(rhs) {
		c.ctx.CursorVars[varName] = true
		return
	}
	if isNonTerminalGormBuilderExpr(rhs) {
		c.ctx.SubqueryVars[varName] = rhs
		return
	}
	if isGormDBResultCallExpr(rhs) {
		c.ctx.GormResultVars[varName] = true
		return
	}
	steps, isGen, okChain := collectGormChainSteps(rhs)
	if !okChain || !isGen || len(steps) == 0 {
		return
	}
	lastStep := steps[len(steps)-1]
	if lastStep.name == "Find" {
		c.ctx.SliceVars[varName] = true
		return
	}
	if (lastStep.name == "First" || lastStep.name == "Take" || lastStep.name == "Last") &&
		!c.ctx.ReturnVarNames[varName] && c.ctx.LocalStructs[varName] == nil {
		var info *localStructInfo
		if genT := c.proc.ResolveGenericCallType(steps[0].call); genT != nil {
			info = buildLocalStructInfoFromTypes(c.proc, varName, genT, c.dialect)
		}
		if info == nil && steps[0].genericTypeExpr != nil {
			info = buildLocalStructInfoFromAST(c.proc, varName, steps[0].genericTypeExpr, c.dialect)
		}
		if info != nil {
			c.ctx.LocalStructs[varName] = info
		}
	}
}

func (c *procVarContextCollector) collectRowsAffectedAndFieldRefs() {
	negatedCalls := collectNegatedCallExprs(c.fn.Body)
	ast.Inspect(c.fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			c.recordSelectorRef(node)
		case *ast.ReturnStmt:
			c.recordReturnStructRefs(node)
		case *ast.CallExpr:
			c.recordNotFoundCallRef(node, negatedCalls)
		}
		return true
	})
}

func collectNegatedCallExprs(body *ast.BlockStmt) map[*ast.CallExpr]bool {
	negatedCalls := make(map[*ast.CallExpr]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		un, ok := n.(*ast.UnaryExpr)
		if !ok || un.Op != token.NOT {
			return true
		}
		if call, ok := unwrapParenExpr(un.X).(*ast.CallExpr); ok {
			negatedCalls[call] = true
		}
		return true
	})
	return negatedCalls
}

func (c *procVarContextCollector) recordSelectorRef(sel *ast.SelectorExpr) {
	xId, ok := sel.X.(*ast.Ident)
	if !ok {
		return
	}
	if c.ctx.GormResultVars[xId.Name] && sel.Sel.Name == "RowsAffected" {
		c.ctx.GormResultNeedsRowsAffected[xId.Name] = true
	}
	if c.ctx.LocalStructs[xId.Name] != nil {
		c.ctx.ReferencedStructFields[xId.Name+"_"+sel.Sel.Name] = true
	}
}

func (c *procVarContextCollector) recordReturnStructRefs(ret *ast.ReturnStmt) {
	for _, resExpr := range ret.Results {
		rId, ok := resExpr.(*ast.Ident)
		if !ok {
			continue
		}
		ls := c.ctx.LocalStructs[rId.Name]
		if ls == nil {
			continue
		}
		for _, fi := range ls.Fields {
			c.ctx.ReferencedStructFields[rId.Name+"_"+fi.GoName] = true
		}
	}
}

func (c *procVarContextCollector) recordNotFoundCallRef(call *ast.CallExpr, negatedCalls map[*ast.CallExpr]bool) {
	targetName, isBareErr, ok := isErrorsIsNotFoundCall(call)
	if !ok {
		return
	}
	if isBareErr && !negatedCalls[call] {
		c.ctx.NeedsLastQueryRowsAffected = true
	} else if !isBareErr && c.ctx.GormResultVars[targetName] {
		c.ctx.GormResultNeedsRowsAffected[targetName] = true
	}
}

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
	if !isPkg || pkgId.Name != "errors" || !isNotFoundSentinelExpr(call.Args[1]) {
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

func recordStructPKInitFromCompLit(varCtx *procVarContext, varName string, ls *localStructInfo, comp *ast.CompositeLit, extractArg func(ast.Expr) string) {
	if varCtx == nil || ls == nil || comp == nil {
		return
	}
	recordStructFieldInitFromCompLit(varCtx, varName, ls, comp, extractArg)
	_, pkGoName := primaryKeyColumn(ls, false)
	if pkGoName == "" {
		delete(varCtx.StructPKInit, varName)
		return
	}
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if keyId, ok := kv.Key.(*ast.Ident); ok && keyId.Name == pkGoName {
			if isZeroLitExpr(kv.Value) {
				delete(varCtx.StructPKInit, varName)
			} else {
				varCtx.StructPKInit[varName] = extractArg(kv.Value)
			}
			return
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
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if keyId, ok := kv.Key.(*ast.Ident); ok && keyId.Name == pkGoName && !isZeroLitExpr(kv.Value) {
			return pkCol, extractArg(kv.Value)
		}
	}
	return "", ""
}

func isMapLitExpr(expr ast.Expr) (*ast.CompositeLit, bool) {
	if expr == nil {
		return nil, false
	}
	comp, ok := unwrapAddrExpr(expr).(*ast.CompositeLit)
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
	comp, ok := unwrapAddrExpr(expr).(*ast.CompositeLit)
	if !ok || comp.Type == nil {
		return nil, false
	}
	switch comp.Type.(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.StructType:
		return comp, true
	}
	return nil, false
}

func isZeroLitExpr(expr ast.Expr, proc ...*parser.Procedure) bool {
	if len(proc) > 0 && proc[0] != nil {
		expr = resolveConstASTExpr(proc[0], expr)
	}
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
			return isZeroLitExpr(e.X, proc...)
		}
	}
	return false
}
