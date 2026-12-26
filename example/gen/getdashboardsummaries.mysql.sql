CREATE PROCEDURE getdashboardsummaries_9774c067(IN p_companyID BIGINT)
BEGIN
	DECLARE v_sumA_ActiveUsers BIGINT DEFAULT 0;
	DECLARE v_sumA_TopRole TEXT DEFAULT '';
	DECLARE v_sumB_OrderCount BIGINT DEFAULT 0;
	DECLARE v_sumB_TotalRevenue DOUBLE DEFAULT 0;
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 3. Multi-Return Hybrid Mode A: (SummaryA, SummaryB, error) — no slice slots, so PostgreSQL
	-- emits a single flattened native RETURNS TABLE row (1 RTT, zero JSON) and MySQL emits 2 ordered SELECTs.
	--
	SELECT COUNT(*) AS active_users, COALESCE(MAX(role), '') AS top_role
	    INTO v_sumA_ActiveUsers, v_sumA_TopRole
	    FROM users
	    WHERE company_id = p_companyID
	      AND deleted_at IS NULL;
	SELECT COUNT(*) AS order_count, COALESCE(SUM(amount), 0) AS total_revenue
	    INTO v_sumB_OrderCount, v_sumB_TotalRevenue
	    FROM orders;
	SELECT v_sumA_ActiveUsers AS active_users, v_sumA_TopRole AS top_role;
	SELECT v_sumB_OrderCount AS order_count, v_sumB_TotalRevenue AS total_revenue;
END;