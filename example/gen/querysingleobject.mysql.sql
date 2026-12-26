CREATE PROCEDURE querysingleobject_8512a8b6()
proc: BEGIN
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
	DECLARE v_u3_ID BIGINT DEFAULT 0;
	DECLARE v_u3_Name TEXT DEFAULT '';
	DECLARE v_u3_Age TINYINT DEFAULT 0;
	DECLARE v_u3_Role TEXT DEFAULT '';
	DECLARE v_u3_CompanyID BIGINT DEFAULT 0;
	DECLARE v_u3_UpdatedAt DATETIME;
	DECLARE v_u3_DeletedAt DATETIME;
	DECLARE v_user_ID BIGINT DEFAULT 0;
	DECLARE v_user_Name TEXT DEFAULT '';
	DECLARE v_user_Age TINYINT DEFAULT 0;
	DECLARE v_user_Role TEXT DEFAULT '';
	DECLARE v_user_CompanyID BIGINT DEFAULT 0;
	DECLARE v_user_UpdatedAt DATETIME;
	DECLARE v_user_DeletedAt DATETIME;
	DECLARE v_result_RowsAffected BIGINT DEFAULT 0;
	DECLARE v_lang_Code TEXT DEFAULT '';
	DECLARE v_lang_Name TEXT DEFAULT '';
	DECLARE v_joinFirst_Code TEXT DEFAULT '';
	DECLARE v_joinFirst_Name TEXT DEFAULT '';
	DECLARE v_joinTake_Code TEXT DEFAULT '';
	DECLARE v_joinTake_Name TEXT DEFAULT '';
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 1. Retrieving a single object (Generics API, Traditional API, First/Take/Last,
	-- no-PK Language struct, Table alias + Join + First vs Take, map destination).
	--
	-- Generics API: First, Take, Last
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_u1_ID, v_u1_Name, v_u1_Age, v_u1_Role, v_u1_CompanyID, v_u1_UpdatedAt, v_u1_DeletedAt
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_u2_ID, v_u2_Name, v_u2_Age, v_u2_Role, v_u2_CompanyID, v_u2_UpdatedAt, v_u2_DeletedAt
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_u3_ID, v_u3_Name, v_u3_Age, v_u3_Role, v_u3_CompanyID, v_u3_UpdatedAt, v_u3_DeletedAt
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY id DESC
	    LIMIT 1;
	-- Traditional API: First, Take, Last + map destination
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SET v_result_RowsAffected = FOUND_ROWS();
	IF v_result_RowsAffected = 0 THEN
		LEAVE proc;
	END IF;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY id DESC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT * FROM users LIMIT 1;
	-- Model without primary key orders by first field (code)
	SELECT code, name FROM languages ORDER BY code ASC LIMIT 1;
	SELECT code, name INTO v_lang_Code, v_lang_Name FROM languages ORDER BY code DESC LIMIT 1;
	-- Table alias + Join + explicit Order: First appends PK ordering, Take does not
	SELECT l.code, l.name
	    INTO v_joinFirst_Code, v_joinFirst_Name
	    FROM languages l
	    JOIN user_languages ul ON ul.language_code = l.code
	    ORDER BY l.name DESC, l.code ASC
	    LIMIT 1;
	SELECT l.code, l.name
	    INTO v_joinTake_Code, v_joinTake_Name
	    FROM languages l
	    JOIN user_languages ul ON ul.language_code = l.code
	    ORDER BY l.name DESC
	    LIMIT 1;
END proc;