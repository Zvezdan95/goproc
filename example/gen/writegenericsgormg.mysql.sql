CREATE PROCEDURE writegenericsgormg_bff5c171(IN p_userID BIGINT, IN p_newName TEXT)
BEGIN
	DECLARE v_ra1 BIGINT DEFAULT 0;
	DECLARE v_ra2 BIGINT DEFAULT 0;
	DECLARE v_ra3 BIGINT DEFAULT 0;
	DECLARE v_ra4 BIGINT DEFAULT 0;
	DECLARE v_u_Name TEXT DEFAULT '';
	DECLARE v_u_Age TINYINT DEFAULT 0;
	DECLARE v_u_Role TEXT DEFAULT '';
	DECLARE v_u_CompanyID BIGINT DEFAULT 0;
	DECLARE v_u_ID BIGINT DEFAULT 0;
	DECLARE v_lang_Code TEXT DEFAULT '';
	DECLARE v_lang_Name TEXT DEFAULT '';
	-- 2. GORM v1.31+ Generics Write API (gorm.G[T]): Create, OnConflict Create, CreateInBatches,
	-- Update, Updates, Soft/Hard Delete (returning rowsAffected), and Exec.
	--
	SET v_u_Name = p_newName;
	SET v_u_Age = 25;
	SET v_u_Role = "starter";
	SET v_u_CompanyID = 1;
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, v_u_Role, v_u_CompanyID, NOW(3), NULL);
	SET v_u_ID = LAST_INSERT_ID();
	SET v_lang_Code = "DE";
	SET v_lang_Name = "German";
	INSERT INTO languages (code, name) VALUES (v_lang_Code, v_lang_Name) ON DUPLICATE KEY UPDATE code = VALUES(code), name = VALUES(name);
	INSERT INTO companies (name, alive) VALUES ("Globex", 1), ("Initech", 0);
	UPDATE users SET name = p_newName, updated_at = NOW(3) WHERE id = p_userID AND deleted_at IS NULL;
	SET v_ra1 = ROW_COUNT();
	UPDATE users SET role = "editor", updated_at = NOW(3) WHERE id = p_userID AND deleted_at IS NULL;
	SET v_ra2 = ROW_COUNT();
	UPDATE users SET deleted_at = NOW(3) WHERE id = 999993 AND deleted_at IS NULL;
	SET v_ra3 = ROW_COUNT();
	DELETE FROM orders WHERE id = 999994;
	SET v_ra4 = ROW_COUNT();
	UPDATE orders SET amount = amount WHERE user_id = p_userID;
	SELECT v_ra1 + v_ra2 + v_ra3 + v_ra4 AS result;
END;