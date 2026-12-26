CREATE PROCEDURE queryconditions_4784f421(IN p_lastWeek DATETIME, IN p_today DATETIME)
BEGIN
	DECLARE v_user_ID BIGINT DEFAULT 0;
	DECLARE v_user_Name TEXT DEFAULT '';
	DECLARE v_user_Age TINYINT DEFAULT 0;
	DECLARE v_user_Role TEXT DEFAULT '';
	DECLARE v_user_CompanyID BIGINT DEFAULT 0;
	DECLARE v_user_UpdatedAt DATETIME;
	DECLARE v_user_DeletedAt DATETIME;
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 4. Conditions: String (including BETWEEN ? AND ?), Struct & Map (including zero values
	-- & explicit search fields), Inline, Not, and Or conditions.
	--
	-- String conditions
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE name = "jinzhu"
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name <> "jinzhu"
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name IN ("jinzhu", "jinzhu 2")
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name LIKE "%jin%"
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = "jinzhu"
	      AND age >= 22
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE updated_at > p_lastWeek
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE updated_at BETWEEN p_lastWeek AND p_today
	      AND deleted_at IS NULL;
	-- Struct & Map conditions (struct skips zero values; map includes zero values; explicit struct search fields)
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE name = "jinzhu"
	      AND age = 20
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = "jinzhu"
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = "jinzhu"
	      AND age = 0
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = "jinzhu"
	      AND age = 0
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE id IN (20, 21, 22)
	      AND deleted_at IS NULL;
	-- Inline conditions
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name <> "jinzhu"
	      AND age > 20
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE age = 20
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE age = 20
	      AND deleted_at IS NULL;
	-- Not conditions
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE NOT (name = "jinzhu")
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name NOT IN ("jinzhu", "jinzhu 2")
	      AND deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE name <> "jinzhu"
	      AND age <> 18
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	    FROM users
	    WHERE id NOT IN (1, 2, 3)
	      AND deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	-- Or conditions
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE (role = "admin" OR role = "super_admin" OR (name = "jinzhu 2" AND age = 18) OR (name = "jinzhu 3" AND age = 19))
	      AND deleted_at IS NULL;
END;