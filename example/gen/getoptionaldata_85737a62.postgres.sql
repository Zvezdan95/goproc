CREATE OR REPLACE FUNCTION
getoptionaldata_85737a62(p_userID BIGINT, p_defaultNote TEXT)
RETURNS TABLE(Notes TEXT)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_Notes TEXT := '';
BEGIN
	IF p_defaultNote IS NULL THEN
		PERFORM notes FROM user_data WHERE id = p_userID;
	END IF;
	v_Notes := p_defaultNote;
	RETURN QUERY SELECT v_Notes AS Notes;
END;
$$;