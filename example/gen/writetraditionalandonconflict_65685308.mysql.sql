CREATE PROCEDURE writetraditionalandonconflict_65685308(IN p_name TEXT, IN p_age TINYINT)
BEGIN
	DECLARE v_user_Name TEXT DEFAULT '';
	DECLARE v_user_Age TINYINT DEFAULT 0;
	DECLARE v_user_Role TEXT DEFAULT '';
	DECLARE v_user_CompanyID BIGINT DEFAULT 0;
	DECLARE v_user_ID BIGINT DEFAULT 0;
	-- 1. GORM Traditional Write Builders (*gorm.DB): Create (auto-ID writeback & batch),
	-- Clauses(clause.OnConflict{...}), Save, Update/UpdateColumn (with gorm.Expr),
	-- Updates/UpdateColumns (struct & map), and Soft Delete vs Unscoped Hard Delete.
	--
	-- Single-row Create with automatic primary-key writeback (LAST_INSERT_ID / RETURNING) and timestamps
	SET v_user_Name = p_name;
	SET v_user_Age = p_age;
	SET v_user_Role = "member";
	SET v_user_CompanyID = 1;
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at) VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(3), NULL);
	SET v_user_ID = LAST_INSERT_ID();
	-- Multi-row batch Create
	INSERT INTO companies (name, alive) VALUES ("Northwind", 1), ("Contoso", 1);
	-- Upsert via clause.OnConflict (DoNothing, AssignmentColumns, and Assignments with gorm.Expr)
	INSERT IGNORE INTO languages (code, name) VALUES ("EN", "English");
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at, id) VALUES (p_name, p_age, "member", 1, NOW(3), NULL, v_user_ID) ON DUPLICATE KEY UPDATE age = users.age + 1, role = "verified";
	-- Save (conditional INSERT vs full-record UPDATE based on user.ID)
	SET v_user_Role = "senior";
	IF v_user_ID = 0 THEN
		INSERT INTO users (name, age, role, company_id, updated_at, deleted_at) VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(3), NULL);
		SET v_user_ID = LAST_INSERT_ID();
	ELSE
		UPDATE users SET name = v_user_Name, age = v_user_Age, role = v_user_Role, company_id = v_user_CompanyID, updated_at = NOW(3), deleted_at = NULL WHERE id = v_user_ID AND deleted_at IS NULL;
	END IF;
	-- Update (sets updated_at) vs UpdateColumn (skips updated_at)
	UPDATE users SET age = age + 1, updated_at = NOW(3) WHERE id = v_user_ID AND deleted_at IS NULL;
	UPDATE users SET role = "lead" WHERE id = v_user_ID AND deleted_at IS NULL;
	-- Updates (struct skips zero values; map includes zero values) vs UpdateColumns
	UPDATE users SET name = p_name, updated_at = NOW(3) WHERE id = v_user_ID AND deleted_at IS NULL;
	UPDATE users SET role = "staff" WHERE id = v_user_ID AND deleted_at IS NULL;
	-- Soft Delete (gorm.DeletedAt -> UPDATE ... SET deleted_at = NOW...) vs Unscoped Hard Delete
	UPDATE users SET deleted_at = NOW(3) WHERE id = 999991 AND deleted_at IS NULL;
	DELETE FROM users WHERE id = 999992;
	SELECT v_user_ID AS result;
END;