CREATE PROCEDURE QuerySelectOrderLimitDistinct_ce8dd2b8()
BEGIN
	DECLARE v_distinctNameCnt BIGINT DEFAULT 0;
	DECLARE v_distinctPairCnt BIGINT DEFAULT 0;
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 5, 6, 7, 9. Select (strings, slice, COALESCE), Order (single, chained, clause.OrderBy/Expr),
	-- Limit & Offset (including -1 cancel in chained queries), and Distinct (Find, Pluck, Count).
	--
	-- Selecting specific fields
	SELECT name, age FROM users WHERE deleted_at IS NULL;
	SELECT name, age FROM users WHERE deleted_at IS NULL;
	SELECT COALESCE(age, 42) FROM users WHERE deleted_at IS NULL;
	-- Order (single, chained, clause.OrderBy with clause.Expr)
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY age desc, name;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY age desc, name;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    ORDER BY FIELD(id,1,2,3);
	-- Limit & Offset including -1 reset in chained queries
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 3;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 10;
	SELECT id, name, age, role, company_id, updated_at, deleted_at FROM users WHERE deleted_at IS NULL;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 18446744073709551615 OFFSET 3;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 10 OFFSET 5;
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE deleted_at IS NULL
	    LIMIT 18446744073709551615 OFFSET 10;
	SELECT id, name, age, role, company_id, updated_at, deleted_at FROM users WHERE deleted_at IS NULL;
	-- Distinct with Find, Pluck, and Count (single & multi-column)
	SELECT DISTINCT name, age FROM users WHERE deleted_at IS NULL ORDER BY name, age desc;
	SELECT DISTINCT name FROM users WHERE deleted_at IS NULL;
	SELECT COUNT(DISTINCT name) INTO v_distinctNameCnt FROM users WHERE deleted_at IS NULL;
	SELECT COUNT(DISTINCT name, age) INTO v_distinctPairCnt FROM users WHERE deleted_at IS NULL;
END;