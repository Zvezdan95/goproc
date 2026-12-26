CREATE OR REPLACE PROCEDURE
queryselectorderlimitdistinct_d1730764()
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
DECLARE
	v_distinctNameCnt BIGINT := 0;
	v_distinctPairCnt BIGINT := 0;
BEGIN
	-- 5, 6, 7, 9. Select (strings, slice, COALESCE), Order (single, chained, clause.OrderBy/Expr),
	-- Limit & Offset (including -1 cancel in chained queries), and Distinct (Find, Pluck, Count).
	--
	-- Selecting specific fields
	PERFORM name, age FROM users WHERE deleted_at IS NULL;
	PERFORM name, age FROM users WHERE deleted_at IS NULL;
	PERFORM COALESCE(age, 42) FROM users WHERE deleted_at IS NULL;
	-- Order (single, chained, clause.OrderBy with clause.Expr)
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY age desc, name;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY age desc, name;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY CASE id WHEN 1 THEN 1 WHEN 2 THEN 2 WHEN 3 THEN 3 ELSE 0 END;
	-- Limit & Offset including -1 reset in chained queries
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 3;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 10;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at FROM users WHERE deleted_at IS NULL;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    OFFSET 3;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 10 OFFSET 5;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    OFFSET 10;
	PERFORM id, name, age, role, company_id, updated_at, deleted_at FROM users WHERE deleted_at IS NULL;
	-- Distinct with Find, Pluck, and Count (single & multi-column)
	PERFORM DISTINCT name, age FROM users WHERE deleted_at IS NULL ORDER BY name, age desc;
	PERFORM DISTINCT name FROM users WHERE deleted_at IS NULL;
	DECLARE
		_prev_0 v_distinctNameCnt%TYPE := v_distinctNameCnt;
	BEGIN
			SELECT COUNT(DISTINCT name) INTO v_distinctNameCnt FROM users WHERE deleted_at IS NULL;
			IF NOT FOUND THEN
					v_distinctNameCnt := _prev_0;
			END IF;
	END;
	DECLARE
		_prev_0 v_distinctPairCnt%TYPE := v_distinctPairCnt;
	BEGIN
			SELECT COUNT(DISTINCT (name, age)) INTO v_distinctPairCnt FROM users WHERE deleted_at IS NULL;
			IF NOT FOUND THEN
					v_distinctPairCnt := _prev_0;
			END IF;
	END;
END;
$$;