CREATE PROCEDURE QueryGroupByHavingAndRows_ffd44e20()
BEGIN
	DECLARE v_grandTotal DOUBLE DEFAULT 0; /* Rows() cursor iteration with Group + Having + defer rows.Close() */
	DECLARE v_dt TEXT DEFAULT '';
	DECLARE v_total DOUBLE DEFAULT 0;
	DECLARE v_summary_Name TEXT DEFAULT '';
	DECLARE v_summary_Total DOUBLE DEFAULT 0;
	DECLARE v_done_rows BOOLEAN DEFAULT FALSE;
	DECLARE cur_rows CURSOR FOR SELECT date(created_at) as date, sum(amount) as total
	    FROM orders
	    GROUP BY date(created_at)
	    HAVING sum(amount) > 100;
	DECLARE CONTINUE HANDLER FOR NOT FOUND SET v_done_rows = TRUE;
	-- 8b. Group By + First(&summary) & Rows() cursor loop with defer rows.Close().
	--
	SELECT name, sum(age) as total
	    INTO v_summary_Name, v_summary_Total
	    FROM users
	    WHERE name LIKE "group%"
	      AND deleted_at IS NULL
	    GROUP BY name
	    LIMIT 1;
	-- Rows() cursor iteration with Group + Having + defer rows.Close()
	OPEN cur_rows;
	cur_rows_loop: LOOP
		SET v_done_rows = FALSE;
		FETCH cur_rows INTO v_dt, v_total;
		IF v_done_rows THEN
			LEAVE cur_rows_loop;
		END IF;
		SET v_grandTotal = v_grandTotal + v_total;
	END LOOP cur_rows_loop;
	CLOSE cur_rows;
	SELECT v_grandTotal AS result;
END;