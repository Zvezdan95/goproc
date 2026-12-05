CREATE OR REPLACE FUNCTION
querygroupbyhaving_1f25a5bc()
RETURNS TABLE(name TEXT, total NUMERIC)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
BEGIN
	-- 8a. Group By & Having returning aggregated summary rows.
	--
	RETURN QUERY SELECT name, sum(age) as total FROM users WHERE deleted_at IS NULL GROUP BY name HAVING name = 'group';
END;
$$;