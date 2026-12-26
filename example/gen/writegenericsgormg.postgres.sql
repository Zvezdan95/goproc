CREATE OR REPLACE FUNCTION
writegenericsgormg_bff5c171(p_userID BIGINT, p_newName TEXT)
RETURNS TABLE(result INTEGER)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_ra1 BIGINT := 0;
	v_ra2 BIGINT := 0;
	v_ra3 BIGINT := 0;
	v_ra4 BIGINT := 0;
	v_u_Name TEXT := '';
	v_u_Age SMALLINT := 0;
	v_u_Role TEXT := '';
	v_u_CompanyID BIGINT := 0;
	v_u_ID BIGINT := 0;
	v_lang_Code TEXT := '';
	v_lang_Name TEXT := '';
BEGIN
	-- 2. GORM v1.31+ Generics Write API (gorm.G[T]): Create, OnConflict Create, CreateInBatches,
	-- Update, Updates, Soft/Hard Delete (returning rowsAffected), and Exec.
	--
	v_u_Name := p_newName;
	v_u_Age := 25;
	v_u_Role := 'starter';
	v_u_CompanyID := 1;
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, v_u_Role, v_u_CompanyID, NOW(), NULL) RETURNING id INTO v_u_ID;
	v_lang_Code := 'DE';
	v_lang_Name := 'German';
	INSERT INTO languages (code, name) VALUES (v_lang_Code, v_lang_Name) ON CONFLICT (code) DO UPDATE SET code = EXCLUDED.code, name = EXCLUDED.name;
	INSERT INTO companies (name, alive) VALUES ('Globex', TRUE), ('Initech', FALSE);
	UPDATE users SET name = p_newName, updated_at = NOW() WHERE id = p_userID AND deleted_at IS NULL;
	GET DIAGNOSTICS v_ra1 = ROW_COUNT;
	UPDATE users SET role = 'editor', updated_at = NOW() WHERE id = p_userID AND deleted_at IS NULL;
	GET DIAGNOSTICS v_ra2 = ROW_COUNT;
	UPDATE users SET deleted_at = NOW() WHERE id = 999993 AND deleted_at IS NULL;
	GET DIAGNOSTICS v_ra3 = ROW_COUNT;
	DELETE FROM orders WHERE id = 999994;
	GET DIAGNOSTICS v_ra4 = ROW_COUNT;
	UPDATE orders SET amount = amount WHERE user_id = p_userID;
	RETURN QUERY SELECT (v_ra1 + v_ra2 + v_ra3 + v_ra4)::INTEGER AS result;
END;
$$;