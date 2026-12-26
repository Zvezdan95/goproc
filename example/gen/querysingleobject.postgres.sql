CREATE OR REPLACE PROCEDURE
querysingleobject_8512a8b6()
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
DECLARE
	v_u1_ID BIGINT := 0;
	v_u1_Name TEXT := '';
	v_u1_Age SMALLINT := 0;
	v_u1_Role TEXT := '';
	v_u1_CompanyID BIGINT := 0;
	v_u1_UpdatedAt TIMESTAMP;
	v_u1_DeletedAt TIMESTAMP;
	v_u2_ID BIGINT := 0;
	v_u2_Name TEXT := '';
	v_u2_Age SMALLINT := 0;
	v_u2_Role TEXT := '';
	v_u2_CompanyID BIGINT := 0;
	v_u2_UpdatedAt TIMESTAMP;
	v_u2_DeletedAt TIMESTAMP;
	v_u3_ID BIGINT := 0;
	v_u3_Name TEXT := '';
	v_u3_Age SMALLINT := 0;
	v_u3_Role TEXT := '';
	v_u3_CompanyID BIGINT := 0;
	v_u3_UpdatedAt TIMESTAMP;
	v_u3_DeletedAt TIMESTAMP;
	v_user_ID BIGINT := 0;
	v_user_Name TEXT := '';
	v_user_Age SMALLINT := 0;
	v_user_Role TEXT := '';
	v_user_CompanyID BIGINT := 0;
	v_user_UpdatedAt TIMESTAMP;
	v_user_DeletedAt TIMESTAMP;
	v_result_RowsAffected BIGINT := 0;
	v_lang_Code TEXT := '';
	v_lang_Name TEXT := '';
	v_joinFirst_Code TEXT := '';
	v_joinFirst_Name TEXT := '';
	v_joinTake_Code TEXT := '';
	v_joinTake_Name TEXT := '';
BEGIN
	-- 1. Retrieving a single object (Generics API, Traditional API, First/Take/Last,
	-- no-PK Language struct, Table alias + Join + First vs Take, map destination).
	--
	-- Generics API: First, Take, Last
	DECLARE
		_prev_0 v_u1_ID%TYPE := v_u1_ID;
		_prev_1 v_u1_Name%TYPE := v_u1_Name;
		_prev_2 v_u1_Age%TYPE := v_u1_Age;
		_prev_3 v_u1_Role%TYPE := v_u1_Role;
		_prev_4 v_u1_CompanyID%TYPE := v_u1_CompanyID;
		_prev_5 v_u1_UpdatedAt%TYPE := v_u1_UpdatedAt;
		_prev_6 v_u1_DeletedAt%TYPE := v_u1_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_u1_ID, v_u1_Name, v_u1_Age, v_u1_Role, v_u1_CompanyID, v_u1_UpdatedAt, v_u1_DeletedAt
			    FROM users
			    WHERE deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_u1_ID := _prev_0;
					v_u1_Name := _prev_1;
					v_u1_Age := _prev_2;
					v_u1_Role := _prev_3;
					v_u1_CompanyID := _prev_4;
					v_u1_UpdatedAt := _prev_5;
					v_u1_DeletedAt := _prev_6;
			END IF;
	END;
	DECLARE
		_prev_0 v_u2_ID%TYPE := v_u2_ID;
		_prev_1 v_u2_Name%TYPE := v_u2_Name;
		_prev_2 v_u2_Age%TYPE := v_u2_Age;
		_prev_3 v_u2_Role%TYPE := v_u2_Role;
		_prev_4 v_u2_CompanyID%TYPE := v_u2_CompanyID;
		_prev_5 v_u2_UpdatedAt%TYPE := v_u2_UpdatedAt;
		_prev_6 v_u2_DeletedAt%TYPE := v_u2_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_u2_ID, v_u2_Name, v_u2_Age, v_u2_Role, v_u2_CompanyID, v_u2_UpdatedAt, v_u2_DeletedAt
			    FROM users
			    WHERE deleted_at IS NULL
			    LIMIT 1;
			IF NOT FOUND THEN
					v_u2_ID := _prev_0;
					v_u2_Name := _prev_1;
					v_u2_Age := _prev_2;
					v_u2_Role := _prev_3;
					v_u2_CompanyID := _prev_4;
					v_u2_UpdatedAt := _prev_5;
					v_u2_DeletedAt := _prev_6;
			END IF;
	END;
	DECLARE
		_prev_0 v_u3_ID%TYPE := v_u3_ID;
		_prev_1 v_u3_Name%TYPE := v_u3_Name;
		_prev_2 v_u3_Age%TYPE := v_u3_Age;
		_prev_3 v_u3_Role%TYPE := v_u3_Role;
		_prev_4 v_u3_CompanyID%TYPE := v_u3_CompanyID;
		_prev_5 v_u3_UpdatedAt%TYPE := v_u3_UpdatedAt;
		_prev_6 v_u3_DeletedAt%TYPE := v_u3_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_u3_ID, v_u3_Name, v_u3_Age, v_u3_Role, v_u3_CompanyID, v_u3_UpdatedAt, v_u3_DeletedAt
			    FROM users
			    WHERE deleted_at IS NULL
			    ORDER BY id DESC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_u3_ID := _prev_0;
					v_u3_Name := _prev_1;
					v_u3_Age := _prev_2;
					v_u3_Role := _prev_3;
					v_u3_CompanyID := _prev_4;
					v_u3_UpdatedAt := _prev_5;
					v_u3_DeletedAt := _prev_6;
			END IF;
	END;
	-- Traditional API: First, Take, Last + map destination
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
			    WHERE deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			GET DIAGNOSTICS v_result_RowsAffected = ROW_COUNT;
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
	IF v_result_RowsAffected = 0 THEN
		RETURN;
	END IF;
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
			    WHERE deleted_at IS NULL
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
			    WHERE deleted_at IS NULL
			    ORDER BY id DESC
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
	    WHERE deleted_at IS NULL
	    ORDER BY id ASC
	    LIMIT 1;
	PERFORM * FROM users LIMIT 1;
	-- Model without primary key orders by first field (code)
	PERFORM code, name FROM languages ORDER BY code ASC LIMIT 1;
	DECLARE
		_prev_0 v_lang_Code%TYPE := v_lang_Code;
		_prev_1 v_lang_Name%TYPE := v_lang_Name;
	BEGIN
			SELECT code, name INTO v_lang_Code, v_lang_Name FROM languages ORDER BY code DESC LIMIT 1;
			IF NOT FOUND THEN
					v_lang_Code := _prev_0;
					v_lang_Name := _prev_1;
			END IF;
	END;
	-- Table alias + Join + explicit Order: First appends PK ordering, Take does not
	DECLARE
		_prev_0 v_joinFirst_Code%TYPE := v_joinFirst_Code;
		_prev_1 v_joinFirst_Name%TYPE := v_joinFirst_Name;
	BEGIN
			SELECT l.code, l.name
			    INTO v_joinFirst_Code, v_joinFirst_Name
			    FROM languages l
			    JOIN user_languages ul ON ul.language_code = l.code
			    ORDER BY l.name DESC, l.code ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_joinFirst_Code := _prev_0;
					v_joinFirst_Name := _prev_1;
			END IF;
	END;
	DECLARE
		_prev_0 v_joinTake_Code%TYPE := v_joinTake_Code;
		_prev_1 v_joinTake_Name%TYPE := v_joinTake_Name;
	BEGIN
			SELECT l.code, l.name
			    INTO v_joinTake_Code, v_joinTake_Name
			    FROM languages l
			    JOIN user_languages ul ON ul.language_code = l.code
			    ORDER BY l.name DESC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_joinTake_Code := _prev_0;
					v_joinTake_Name := _prev_1;
			END IF;
	END;
END;
$$;