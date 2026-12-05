CREATE PROCEDURE queryscanexamples_db99df35()
BEGIN
	DECLARE v_single_Name TEXT DEFAULT '';
	DECLARE v_single_Age INT DEFAULT 0;
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 11. Scan: Query Builder + Raw SQL.
	--
	SELECT name, age INTO v_single_Name, v_single_Age FROM users WHERE name = "Antonio";
	SELECT name, age, email FROM users WHERE name = "Antonio";
END;