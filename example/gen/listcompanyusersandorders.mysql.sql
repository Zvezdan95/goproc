CREATE PROCEDURE listcompanyusersandorders_7bed380e(IN p_companyID BIGINT, IN p_minAmount DOUBLE)
BEGIN
	-- 4. Multi-Return Hybrid Mode B: ([]QueryUser, []QueryOrder, error) — contains slice slots, so
	-- PostgreSQL emits a single-RTT RETURNS JSONB payload (decoded via gormproc.ScanMultiJSON) and
	-- MySQL emits ordered multi-result-set SELECTs.
	--
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	    FROM users
	    WHERE company_id = p_companyID
	      AND deleted_at IS NULL
	    ORDER BY id ASC;
	SELECT id, user_id, amount, finished_at, created_at
	    FROM orders
	    WHERE amount >= p_minAmount
	    ORDER BY id ASC;
END;