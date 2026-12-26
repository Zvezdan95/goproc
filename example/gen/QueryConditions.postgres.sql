CREATE OR REPLACE PROCEDURE
QueryConditions_fffce197(p_lastWeek TIMESTAMP, p_today TIMESTAMP)
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
DECLARE
	v_user_ID BIGINT := 0;
	v_user_Name TEXT := '';
	v_user_Age SMALLINT := 0;
	v_user_Role TEXT := '';
	v_user_CompanyID BIGINT := 0;
	v_user_UpdatedAt TIMESTAMP;
	v_user_DeletedAt TIMESTAMP;
BEGIN
	-- 4. Conditions: String (including BETWEEN ? AND ?), Struct & Map (including zero values
	-- & explicit search fields), Inline, Not, and Or conditions.
	--
	-- String conditions
	DECLARE
		_prev_0 v_user_ID%TYPE := v_user_ID;
		_prev_1 v_user_Name%TYPE := v_user_Name;
		_prev_2 v_user_Age%TYPE := v_user_Age;
		_prev_3 v_user_Role%TYPE := v_user_Role;
		_prev_4 v_user_CompanyID%TYPE := v_user_CompanyID;
		_prev_5 v_user_UpdatedAt%TYPE := v_user_UpdatedAt;
		_prev_6 v_user_DeletedAt%TYPE := v_user_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
			    FROM users
			    WHERE name = 'jinzhu'
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_user_ID := _prev_0;
					v_user_Name := _prev_1;
					v_user_Age := _prev_2;
					v_user_Role := _prev_3;
					v_user_CompanyID := _prev_4;
					v_user_UpdatedAt := _prev_5;
					v_user_DeletedAt := _prev_6;
			END IF;
	END;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name <> 'jinzhu'
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name IN ('jinzhu', 'jinzhu 2')
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name LIKE '%jin%'
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = 'jinzhu'
	      AND age >= 22
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE updated_at > p_lastWeek
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE updated_at BETWEEN p_lastWeek AND p_today
	      AND deleted_at IS NULL;
	-- Struct & Map conditions (struct skips zero values; map includes zero values; explicit struct search fields)
	DECLARE
		_prev_0 v_user_ID%TYPE := v_user_ID;
		_prev_1 v_user_Name%TYPE := v_user_Name;
		_prev_2 v_user_Age%TYPE := v_user_Age;
		_prev_3 v_user_Role%TYPE := v_user_Role;
		_prev_4 v_user_CompanyID%TYPE := v_user_CompanyID;
		_prev_5 v_user_UpdatedAt%TYPE := v_user_UpdatedAt;
		_prev_6 v_user_DeletedAt%TYPE := v_user_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
			    FROM users
			    WHERE name = 'jinzhu'
			      AND age = 20
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_user_ID := _prev_0;
					v_user_Name := _prev_1;
					v_user_Age := _prev_2;
					v_user_Role := _prev_3;
					v_user_CompanyID := _prev_4;
					v_user_UpdatedAt := _prev_5;
					v_user_DeletedAt := _prev_6;
			END IF;
	END;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = 'jinzhu'
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = 'jinzhu'
	      AND age = 0
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name = 'jinzhu'
	      AND age = 0
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE id IN (20, 21, 22)
	      AND deleted_at IS NULL;
	-- Inline conditions
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name <> 'jinzhu'
	      AND age > 20
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE age = 20
	      AND deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE age = 20
	      AND deleted_at IS NULL;
	-- Not conditions
	DECLARE
		_prev_0 v_user_ID%TYPE := v_user_ID;
		_prev_1 v_user_Name%TYPE := v_user_Name;
		_prev_2 v_user_Age%TYPE := v_user_Age;
		_prev_3 v_user_Role%TYPE := v_user_Role;
		_prev_4 v_user_CompanyID%TYPE := v_user_CompanyID;
		_prev_5 v_user_UpdatedAt%TYPE := v_user_UpdatedAt;
		_prev_6 v_user_DeletedAt%TYPE := v_user_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
			    FROM users
			    WHERE NOT (name = 'jinzhu')
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_user_ID := _prev_0;
					v_user_Name := _prev_1;
					v_user_Age := _prev_2;
					v_user_Role := _prev_3;
					v_user_CompanyID := _prev_4;
					v_user_UpdatedAt := _prev_5;
					v_user_DeletedAt := _prev_6;
			END IF;
	END;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE name NOT IN ('jinzhu', 'jinzhu 2')
	      AND deleted_at IS NULL;
	DECLARE
		_prev_0 v_user_ID%TYPE := v_user_ID;
		_prev_1 v_user_Name%TYPE := v_user_Name;
		_prev_2 v_user_Age%TYPE := v_user_Age;
		_prev_3 v_user_Role%TYPE := v_user_Role;
		_prev_4 v_user_CompanyID%TYPE := v_user_CompanyID;
		_prev_5 v_user_UpdatedAt%TYPE := v_user_UpdatedAt;
		_prev_6 v_user_DeletedAt%TYPE := v_user_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
			    FROM users
			    WHERE name <> 'jinzhu'
			      AND age <> 18
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_user_ID := _prev_0;
					v_user_Name := _prev_1;
					v_user_Age := _prev_2;
					v_user_Role := _prev_3;
					v_user_CompanyID := _prev_4;
					v_user_UpdatedAt := _prev_5;
					v_user_DeletedAt := _prev_6;
			END IF;
	END;
	DECLARE
		_prev_0 v_user_ID%TYPE := v_user_ID;
		_prev_1 v_user_Name%TYPE := v_user_Name;
		_prev_2 v_user_Age%TYPE := v_user_Age;
		_prev_3 v_user_Role%TYPE := v_user_Role;
		_prev_4 v_user_CompanyID%TYPE := v_user_CompanyID;
		_prev_5 v_user_UpdatedAt%TYPE := v_user_UpdatedAt;
		_prev_6 v_user_DeletedAt%TYPE := v_user_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
			    FROM users
			    WHERE id NOT IN (1, 2, 3)
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_user_ID := _prev_0;
					v_user_Name := _prev_1;
					v_user_Age := _prev_2;
					v_user_Role := _prev_3;
					v_user_CompanyID := _prev_4;
					v_user_UpdatedAt := _prev_5;
					v_user_DeletedAt := _prev_6;
			END IF;
	END;
	-- Or conditions
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE (role = 'admin' OR role = 'super_admin' OR (name = 'jinzhu 2' AND age = 18) OR (name = 'jinzhu 3' AND age = 19))
	      AND deleted_at IS NULL;
END;
$$;