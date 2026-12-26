CREATE PROCEDURE queryallobjects_6467755b()
BEGIN
	DECLARE v_result_RowsAffected BIGINT DEFAULT 0;
	-- 3. Retrieving all objects with Find(&users) + RowsAffected.
	--
	SELECT id, name, age, role, company_id, updated_at, deleted_at FROM users WHERE deleted_at IS NULL;
	SET v_result_RowsAffected = FOUND_ROWS();
END;