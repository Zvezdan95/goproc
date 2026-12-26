CREATE OR REPLACE FUNCTION
QueryGroupByHaving_9951b3a0()
RETURNS TABLE(name TEXT, total NUMERIC)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
BEGIN
	-- 8a. Group By & Having returning aggregated summary rows.
	--
	RETURN QUERY SELECT name::TEXT, (sum(age))::NUMERIC as total
	    FROM users
	    WHERE deleted_at IS NULL
	    GROUP BY name
	    HAVING name = 'group';
END;
$$;