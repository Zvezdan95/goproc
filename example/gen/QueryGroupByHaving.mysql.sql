CREATE PROCEDURE QueryGroupByHaving_9951b3a0()
BEGIN
	-- 8a. Group By & Having returning aggregated summary rows.
	--
	SELECT name, sum(age) as total
	    FROM users
	    WHERE deleted_at IS NULL
	    GROUP BY name
	    HAVING name = "group";
END;