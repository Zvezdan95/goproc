CREATE OR REPLACE FUNCTION
ProcessBilling_4159d95b(p_userID BIGINT, p_amount NUMERIC)
RETURNS TABLE(id BIGINT, total NUMERIC)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
BEGIN
	IF p_amount <= 0 THEN
		RAISE EXCEPTION 'amount must be greater than zero';
	END IF;
	RETURN QUERY SELECT id::BIGINT, total::NUMERIC FROM invoices WHERE user_id = p_userID;
END;
$$;