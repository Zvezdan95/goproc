CREATE OR REPLACE FUNCTION
queryallobjects_6467755b()
RETURNS TABLE(id BIGINT, name TEXT, age SMALLINT, role TEXT, company_id BIGINT, updated_at TIMESTAMP, deleted_at TIMESTAMP)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_result_RowsAffected BIGINT := 0;
BEGIN
	-- 3. Retrieving all objects with Find(&users) + RowsAffected.
	--
	RETURN QUERY SELECT id::BIGINT, name::TEXT, age::SMALLINT, role::TEXT, company_id::BIGINT, updated_at::TIMESTAMP, deleted_at::TIMESTAMP FROM users WHERE deleted_at IS NULL;
	GET DIAGNOSTICS v_result_RowsAffected = ROW_COUNT;
END;
$$;