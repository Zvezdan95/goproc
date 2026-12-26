CREATE OR REPLACE FUNCTION
querygroupbyhavingandrows_ada57eaf()
RETURNS TABLE(result NUMERIC)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_grandTotal NUMERIC := 0; /* Rows() cursor iteration with Group + Having + defer rows.Close() */
	v_dt TEXT := '';
	v_total NUMERIC := 0;
	v_summary_Name TEXT := '';
	v_summary_Total NUMERIC := 0;
	v_rec_rows RECORD;
BEGIN
	-- 8b. Group By + First(&summary) & Rows() cursor loop with defer rows.Close().
	--
	DECLARE
		_prev_0 v_summary_Name%TYPE := v_summary_Name;
		_prev_1 v_summary_Total%TYPE := v_summary_Total;
	BEGIN
			SELECT name, sum(age) as total
			    INTO v_summary_Name, v_summary_Total
			    FROM users
			    WHERE name LIKE 'group%'
			      AND deleted_at IS NULL
			    GROUP BY name
			    LIMIT 1;
			IF NOT FOUND THEN
					v_summary_Name := _prev_0;
					v_summary_Total := _prev_1;
			END IF;
	END;
	-- Rows() cursor iteration with Group + Having + defer rows.Close()
	FOR v_rec_rows IN SELECT date(created_at) as date, sum(amount) as total
	    FROM orders
	    GROUP BY date(created_at)
	    HAVING sum(amount) > 100
	LOOP
		v_dt := v_rec_rows.date;
		v_total := v_rec_rows.total;
		v_grandTotal := v_grandTotal + v_total;
	END LOOP;
	RETURN QUERY SELECT (v_grandTotal)::NUMERIC AS result;
END;
$$;