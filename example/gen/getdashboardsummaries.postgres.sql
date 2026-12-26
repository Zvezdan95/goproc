CREATE OR REPLACE FUNCTION
getdashboardsummaries_9774c067(p_companyID BIGINT)
RETURNS TABLE(_r0_active_users BIGINT, _r0_top_role TEXT, _r1_order_count BIGINT, _r1_total_revenue NUMERIC)
LANGUAGE plpgsql AS $$
#variable_conflict use_column
DECLARE
	v_sumA_ActiveUsers BIGINT := 0;
	v_sumA_TopRole TEXT := '';
	v_sumB_OrderCount BIGINT := 0;
	v_sumB_TotalRevenue NUMERIC := 0;
BEGIN
	-- 3. Multi-Return Hybrid Mode A: (SummaryA, SummaryB, error) — no slice slots, so PostgreSQL
	-- emits a single flattened native RETURNS TABLE row (1 RTT, zero JSON) and MySQL emits 2 ordered SELECTs.
	--
	DECLARE
		_prev_0 v_sumA_ActiveUsers%TYPE := v_sumA_ActiveUsers;
		_prev_1 v_sumA_TopRole%TYPE := v_sumA_TopRole;
	BEGIN
			SELECT COUNT(*) AS active_users, COALESCE(MAX(role), '') AS top_role
			    INTO v_sumA_ActiveUsers, v_sumA_TopRole
			    FROM users
			    WHERE company_id = p_companyID
			      AND deleted_at IS NULL;
			IF NOT FOUND THEN
					v_sumA_ActiveUsers := _prev_0;
					v_sumA_TopRole := _prev_1;
			END IF;
	END;
	DECLARE
		_prev_0 v_sumB_OrderCount%TYPE := v_sumB_OrderCount;
		_prev_1 v_sumB_TotalRevenue%TYPE := v_sumB_TotalRevenue;
	BEGIN
			SELECT COUNT(*) AS order_count, COALESCE(SUM(amount), 0) AS total_revenue
			    INTO v_sumB_OrderCount, v_sumB_TotalRevenue
			    FROM orders;
			IF NOT FOUND THEN
					v_sumB_OrderCount := _prev_0;
					v_sumB_TotalRevenue := _prev_1;
			END IF;
	END;
	RETURN QUERY SELECT (v_sumA_ActiveUsers)::BIGINT AS _r0_active_users, (v_sumA_TopRole)::TEXT AS _r0_top_role, (v_sumB_OrderCount)::BIGINT AS _r1_order_count, (v_sumB_TotalRevenue)::NUMERIC AS _r1_total_revenue;
END;
$$;