CREATE PROCEDURE querygroupbyhaving_d5f5edeb()
BEGIN
	-- 8a. Group By & Having returning aggregated summary rows.
	--
	SELECT name, sum(age) as total FROM users WHERE deleted_at IS NULL GROUP BY name HAVING name = "group";
END;