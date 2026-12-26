CREATE OR REPLACE FUNCTION
listcompanyusersandorders_d1349ede(p_companyID BIGINT, p_minAmount NUMERIC)
RETURNS JSONB
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
DECLARE
	v__slice_users JSONB := '[]'::jsonb;
	v__slice_orders JSONB := '[]'::jsonb;
BEGIN
	-- 4. Multi-Return Hybrid Mode B: ([]QueryUser, []QueryOrder, error) — contains slice slots, so
	-- PostgreSQL emits a single-RTT RETURNS JSONB payload (decoded via gormproc.ScanMultiJSON) and
	-- MySQL emits ordered multi-result-set SELECTs.
	--
	SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_users FROM (SELECT id, name, age, role, company_id, updated_at, deleted_at FROM users WHERE company_id = p_companyID AND deleted_at IS NULL ORDER BY id ASC) AS _gp_q;
	SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_orders FROM (SELECT id, user_id, amount, finished_at, created_at FROM orders WHERE amount >= p_minAmount ORDER BY id ASC) AS _gp_q;
	RETURN jsonb_build_object('r0', v__slice_users, 'r1', v__slice_orders);
END;
$$;