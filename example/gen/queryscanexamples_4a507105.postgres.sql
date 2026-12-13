CREATE OR REPLACE FUNCTION
queryscanexamples_4a507105()
RETURNS TABLE(name TEXT, age INTEGER, email TEXT)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_single_Name TEXT := '';
	v_single_Age INTEGER := 0;
BEGIN
	-- 11. Scan: Query Builder + Raw SQL.
	--
	DECLARE
		_prev_0 v_single_Name%TYPE := v_single_Name;
		_prev_1 v_single_Age%TYPE := v_single_Age;
	BEGIN
			SELECT name, age INTO v_single_Name, v_single_Age FROM users WHERE name = 'Antonio';
			IF NOT FOUND THEN
					v_single_Name := _prev_0;
					v_single_Age := _prev_1;
			END IF;
	END;
	RETURN QUERY SELECT name::TEXT, age::INTEGER, email::TEXT FROM users WHERE name = 'Antonio';
END;
$$;