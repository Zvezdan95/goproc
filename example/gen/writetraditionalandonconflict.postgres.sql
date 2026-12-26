CREATE OR REPLACE FUNCTION
writetraditionalandonconflict_65685308(p_name TEXT, p_age SMALLINT)
RETURNS TABLE(result BIGINT)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_user_Name TEXT := '';
	v_user_Age SMALLINT := 0;
	v_user_Role TEXT := '';
	v_user_CompanyID BIGINT := 0;
	v_user_ID BIGINT := 0;
BEGIN
	-- 1. GORM Traditional Write Builders (*gorm.DB): Create (auto-ID writeback & batch),
	-- Clauses(clause.OnConflict{...}), Save, Update/UpdateColumn (with gorm.Expr),
	-- Updates/UpdateColumns (struct & map), and Soft Delete vs Unscoped Hard Delete.
	--
	-- Single-row Create with automatic primary-key writeback (LAST_INSERT_ID / RETURNING) and timestamps
	v_user_Name := p_name;
	v_user_Age := p_age;
	v_user_Role := 'member';
	v_user_CompanyID := 1;
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at) VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(), NULL) RETURNING id INTO v_user_ID;
	-- Multi-row batch Create
	INSERT INTO companies (name, alive) VALUES ('Northwind', TRUE), ('Contoso', TRUE);
	-- Upsert via clause.OnConflict (DoNothing, AssignmentColumns, and Assignments with gorm.Expr)
	INSERT INTO languages (code, name) VALUES ('EN', 'English') ON CONFLICT DO NOTHING;
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at, id) VALUES (p_name, p_age, 'member', 1, NOW(), NULL, v_user_ID) ON CONFLICT (id) DO UPDATE SET age = users.age + 1, role = 'verified';
	-- Save (conditional INSERT vs full-record UPDATE based on user.ID)
	v_user_Role := 'senior';
	IF v_user_ID = 0 THEN
		INSERT INTO users (name, age, role, company_id, updated_at, deleted_at) VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(), NULL) RETURNING id INTO v_user_ID;
	ELSE
		UPDATE users SET name = v_user_Name, age = v_user_Age, role = v_user_Role, company_id = v_user_CompanyID, updated_at = NOW(), deleted_at = NULL WHERE id = v_user_ID AND deleted_at IS NULL;
	END IF;
	-- Update (sets updated_at) vs UpdateColumn (skips updated_at)
	UPDATE users SET age = age + 1, updated_at = NOW() WHERE id = v_user_ID AND deleted_at IS NULL;
	UPDATE users SET role = 'lead' WHERE id = v_user_ID AND deleted_at IS NULL;
	-- Updates (struct skips zero values; map includes zero values) vs UpdateColumns
	UPDATE users SET name = p_name, updated_at = NOW() WHERE id = v_user_ID AND deleted_at IS NULL;
	UPDATE users SET role = 'staff' WHERE id = v_user_ID AND deleted_at IS NULL;
	-- Soft Delete (gorm.DeletedAt -> UPDATE ... SET deleted_at = NOW...) vs Unscoped Hard Delete
	UPDATE users SET deleted_at = NOW() WHERE id = 999991 AND deleted_at IS NULL;
	DELETE FROM users WHERE id = 999992;
	RETURN QUERY SELECT (v_user_ID)::BIGINT AS result;
END;
$$;