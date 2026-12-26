CREATE OR REPLACE FUNCTION
QueryByPrimaryKey_1ee6b46b(p_uuid TEXT)
RETURNS TABLE(id BIGINT, name TEXT, age SMALLINT, role TEXT, company_id BIGINT, updated_at TIMESTAMP, deleted_at TIMESTAMP)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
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
	v_u3_ID TEXT := '';
	v_u3_Name TEXT := '';
	v_u3_DeletedAt TIMESTAMP;
	v_user_ID BIGINT := 0;
	v_user_Name TEXT := '';
	v_user_Age SMALLINT := 0;
	v_user_Role TEXT := '';
	v_user_CompanyID BIGINT := 0;
	v_user_UpdatedAt TIMESTAMP;
	v_user_DeletedAt TIMESTAMP;
	v_uuidUser_ID TEXT := '';
	v_uuidUser_Name TEXT := '';
	v_uuidUser_DeletedAt TIMESTAMP;
	v_preUser_ID BIGINT := 0;
	v_preUser_Name TEXT := '';
	v_preUser_Age SMALLINT := 0;
	v_preUser_Role TEXT := '';
	v_preUser_CompanyID BIGINT := 0;
	v_preUser_UpdatedAt TIMESTAMP;
	v_preUser_DeletedAt TIMESTAMP;
	v_preUser2_ID BIGINT := 0;
	v_preUser2_Name TEXT := '';
	v_preUser2_Age SMALLINT := 0;
	v_preUser2_Role TEXT := '';
	v_preUser2_CompanyID BIGINT := 0;
	v_preUser2_UpdatedAt TIMESTAMP;
	v_preUser2_DeletedAt TIMESTAMP;
	v_preModelResult_ID BIGINT := 0;
	v_preModelResult_Name TEXT := '';
	v_preModelResult_Age SMALLINT := 0;
	v_preModelResult_Role TEXT := '';
	v_preModelResult_CompanyID BIGINT := 0;
	v_preModelResult_UpdatedAt TIMESTAMP;
	v_preModelResult_DeletedAt TIMESTAMP;
BEGIN
	-- 2. Retrieving objects with primary key (Generics + Traditional + numeric/string/slice/UUID
	-- + pre-populated PK + gorm.DeletedAt soft-delete + Unscoped).
	--
	-- Generics API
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
			    WHERE id = 10
			      AND deleted_at IS NULL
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
			    WHERE id = '10'
			      AND deleted_at IS NULL
			    ORDER BY id ASC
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
		_prev_2 v_u3_DeletedAt%TYPE := v_u3_DeletedAt;
	BEGIN
			SELECT id, name, deleted_at
			    INTO v_u3_ID, v_u3_Name, v_u3_DeletedAt
			    FROM uuid_users
			    WHERE id = p_uuid
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_u3_ID := _prev_0;
					v_u3_Name := _prev_1;
					v_u3_DeletedAt := _prev_2;
			END IF;
	END;
	-- Traditional API with numeric/string/UUID primary keys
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
			    WHERE id = 10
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
			    WHERE id = '10'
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
		_prev_0 v_uuidUser_ID%TYPE := v_uuidUser_ID;
		_prev_1 v_uuidUser_Name%TYPE := v_uuidUser_Name;
		_prev_2 v_uuidUser_DeletedAt%TYPE := v_uuidUser_DeletedAt;
	BEGIN
			SELECT id, name, deleted_at
			    INTO v_uuidUser_ID, v_uuidUser_Name, v_uuidUser_DeletedAt
			    FROM uuid_users
			    WHERE id = p_uuid
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_uuidUser_ID := _prev_0;
					v_uuidUser_Name := _prev_1;
					v_uuidUser_DeletedAt := _prev_2;
			END IF;
	END;
	-- Pre-populated PK on destination & Model(QueryUser{ID: 10})
	v_preUser_ID := 10;
	DECLARE
		_prev_0 v_preUser_ID%TYPE := v_preUser_ID;
		_prev_1 v_preUser_Name%TYPE := v_preUser_Name;
		_prev_2 v_preUser_Age%TYPE := v_preUser_Age;
		_prev_3 v_preUser_Role%TYPE := v_preUser_Role;
		_prev_4 v_preUser_CompanyID%TYPE := v_preUser_CompanyID;
		_prev_5 v_preUser_UpdatedAt%TYPE := v_preUser_UpdatedAt;
		_prev_6 v_preUser_DeletedAt%TYPE := v_preUser_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_preUser_ID, v_preUser_Name, v_preUser_Age, v_preUser_Role, v_preUser_CompanyID, v_preUser_UpdatedAt, v_preUser_DeletedAt
			    FROM users
			    WHERE id = 10
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_preUser_ID := _prev_0;
					v_preUser_Name := _prev_1;
					v_preUser_Age := _prev_2;
					v_preUser_Role := _prev_3;
					v_preUser_CompanyID := _prev_4;
					v_preUser_UpdatedAt := _prev_5;
					v_preUser_DeletedAt := _prev_6;
			END IF;
	END;
	v_preUser2_ID := 10;
	DECLARE
		_prev_0 v_preUser2_ID%TYPE := v_preUser2_ID;
		_prev_1 v_preUser2_Name%TYPE := v_preUser2_Name;
		_prev_2 v_preUser2_Age%TYPE := v_preUser2_Age;
		_prev_3 v_preUser2_Role%TYPE := v_preUser2_Role;
		_prev_4 v_preUser2_CompanyID%TYPE := v_preUser2_CompanyID;
		_prev_5 v_preUser2_UpdatedAt%TYPE := v_preUser2_UpdatedAt;
		_prev_6 v_preUser2_DeletedAt%TYPE := v_preUser2_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_preUser2_ID, v_preUser2_Name, v_preUser2_Age, v_preUser2_Role, v_preUser2_CompanyID, v_preUser2_UpdatedAt, v_preUser2_DeletedAt
			    FROM users
			    WHERE id = 10
			      AND id = 20
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_preUser2_ID := _prev_0;
					v_preUser2_Name := _prev_1;
					v_preUser2_Age := _prev_2;
					v_preUser2_Role := _prev_3;
					v_preUser2_CompanyID := _prev_4;
					v_preUser2_UpdatedAt := _prev_5;
					v_preUser2_DeletedAt := _prev_6;
			END IF;
	END;
	DECLARE
		_prev_0 v_preModelResult_ID%TYPE := v_preModelResult_ID;
		_prev_1 v_preModelResult_Name%TYPE := v_preModelResult_Name;
		_prev_2 v_preModelResult_Age%TYPE := v_preModelResult_Age;
		_prev_3 v_preModelResult_Role%TYPE := v_preModelResult_Role;
		_prev_4 v_preModelResult_CompanyID%TYPE := v_preModelResult_CompanyID;
		_prev_5 v_preModelResult_UpdatedAt%TYPE := v_preModelResult_UpdatedAt;
		_prev_6 v_preModelResult_DeletedAt%TYPE := v_preModelResult_DeletedAt;
	BEGIN
			SELECT id, name, age, role, company_id, updated_at, deleted_at
			    INTO v_preModelResult_ID, v_preModelResult_Name, v_preModelResult_Age, v_preModelResult_Role, v_preModelResult_CompanyID, v_preModelResult_UpdatedAt, v_preModelResult_DeletedAt
			    FROM users
			    WHERE id = 10
			      AND deleted_at IS NULL
			    ORDER BY id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_preModelResult_ID := _prev_0;
					v_preModelResult_Name := _prev_1;
					v_preModelResult_Age := _prev_2;
					v_preModelResult_Role := _prev_3;
					v_preModelResult_CompanyID := _prev_4;
					v_preModelResult_UpdatedAt := _prev_5;
					v_preModelResult_DeletedAt := _prev_6;
			END IF;
	END;
	-- Unscoped bypasses gorm.DeletedAt filter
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
			    WHERE id = 10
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
	-- Generics Find with slice IN ? (sole returned result set)
	RETURN QUERY SELECT id::BIGINT, name::TEXT, age::SMALLINT, role::TEXT, company_id::BIGINT, updated_at::TIMESTAMP, deleted_at::TIMESTAMP
	    FROM users
	    WHERE id IN (1, 2, 3)
	      AND deleted_at IS NULL;
END;
$$;