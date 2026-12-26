CREATE PROCEDURE QueryByPrimaryKey_1ee6b46b(IN p_uuid TEXT)
BEGIN
	DECLARE v_u1_ID BIGINT DEFAULT 0;
	DECLARE v_u1_Name TEXT DEFAULT '';
	DECLARE v_u1_Age TINYINT DEFAULT 0;
	DECLARE v_u1_Role TEXT DEFAULT '';
	DECLARE v_u1_CompanyID BIGINT DEFAULT 0;
	DECLARE v_u1_UpdatedAt DATETIME;
	DECLARE v_u1_DeletedAt DATETIME;
	DECLARE v_u2_ID BIGINT DEFAULT 0;
	DECLARE v_u2_Name TEXT DEFAULT '';
	DECLARE v_u2_Age TINYINT DEFAULT 0;
	DECLARE v_u2_Role TEXT DEFAULT '';
	DECLARE v_u2_CompanyID BIGINT DEFAULT 0;
	DECLARE v_u2_UpdatedAt DATETIME;
	DECLARE v_u2_DeletedAt DATETIME;
	DECLARE v_u3_ID TEXT DEFAULT '';
	DECLARE v_u3_Name TEXT DEFAULT '';
	DECLARE v_u3_DeletedAt DATETIME;
	DECLARE v_user_ID BIGINT DEFAULT 0;
	DECLARE v_user_Name TEXT DEFAULT '';
	DECLARE v_user_Age TINYINT DEFAULT 0;
	DECLARE v_user_Role TEXT DEFAULT '';
	DECLARE v_user_CompanyID BIGINT DEFAULT 0;
	DECLARE v_user_UpdatedAt DATETIME;
	DECLARE v_user_DeletedAt DATETIME;
	DECLARE v_uuidUser_ID TEXT DEFAULT '';
	DECLARE v_uuidUser_Name TEXT DEFAULT '';
	DECLARE v_uuidUser_DeletedAt DATETIME;
	DECLARE v_preUser_ID BIGINT DEFAULT 0;
	DECLARE v_preUser_Name TEXT DEFAULT '';
	DECLARE v_preUser_Age TINYINT DEFAULT 0;
	DECLARE v_preUser_Role TEXT DEFAULT '';
	DECLARE v_preUser_CompanyID BIGINT DEFAULT 0;
	DECLARE v_preUser_UpdatedAt DATETIME;
	DECLARE v_preUser_DeletedAt DATETIME;
	DECLARE v_preUser2_ID BIGINT DEFAULT 0;
	DECLARE v_preUser2_Name TEXT DEFAULT '';
	DECLARE v_preUser2_Age TINYINT DEFAULT 0;
	DECLARE v_preUser2_Role TEXT DEFAULT '';
	DECLARE v_preUser2_CompanyID BIGINT DEFAULT 0;
	DECLARE v_preUser2_UpdatedAt DATETIME;
	DECLARE v_preUser2_DeletedAt DATETIME;
	DECLARE v_preModelResult_ID BIGINT DEFAULT 0;
	DECLARE v_preModelResult_Name TEXT DEFAULT '';
	DECLARE v_preModelResult_Age TINYINT DEFAULT 0;
	DECLARE v_preModelResult_Role TEXT DEFAULT '';
	DECLARE v_preModelResult_CompanyID BIGINT DEFAULT 0;
	DECLARE v_preModelResult_UpdatedAt DATETIME;
	DECLARE v_preModelResult_DeletedAt DATETIME;
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 2. Retrieving objects with primary key (Generics + Traditional + numeric/string/slice/UUID
	-- + pre-populated PK + gorm.DeletedAt soft-delete + Unscoped).
	--
	-- Generics API
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_u1_ID, v_u1_Name, v_u1_Age, v_u1_Role, v_u1_CompanyID, v_u1_UpdatedAt, v_u1_DeletedAt
	    FROM users
	    WHERE id = 10
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_u2_ID, v_u2_Name, v_u2_Age, v_u2_Role, v_u2_CompanyID, v_u2_UpdatedAt, v_u2_DeletedAt
	    FROM users
	    WHERE id = "10"
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, deleted_at
	    INTO v_u3_ID, v_u3_Name, v_u3_DeletedAt
	    FROM uuid_users
	    WHERE id = p_uuid
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	-- Traditional API with numeric/string/UUID primary keys
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE id = 10
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE id = "10"
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, deleted_at
	    INTO v_uuidUser_ID, v_uuidUser_Name, v_uuidUser_DeletedAt
	    FROM uuid_users
	    WHERE id = p_uuid
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	-- Pre-populated PK on destination & Model(QueryUser{ID: 10})
	SET v_preUser_ID = 10;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_preUser_ID, v_preUser_Name, v_preUser_Age, v_preUser_Role, v_preUser_CompanyID, v_preUser_UpdatedAt, v_preUser_DeletedAt
	    FROM users
	    WHERE id = 10
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SET v_preUser2_ID = 10;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_preUser2_ID, v_preUser2_Name, v_preUser2_Age, v_preUser2_Role, v_preUser2_CompanyID, v_preUser2_UpdatedAt, v_preUser2_DeletedAt
	    FROM users
	    WHERE id = 10
	      AND id = 20
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_preModelResult_ID, v_preModelResult_Name, v_preModelResult_Age, v_preModelResult_Role, v_preModelResult_CompanyID, v_preModelResult_UpdatedAt, v_preModelResult_DeletedAt
	    FROM users
	    WHERE id = 10
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	-- Unscoped bypasses gorm.DeletedAt filter
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE id = 10
	    ORDER BY id ASC
	    LIMIT 1;
	-- Generics Find with slice IN ? (sole returned result set)
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE id IN (1, 2, 3)
	      AND deleted_at IS NULL;
END;