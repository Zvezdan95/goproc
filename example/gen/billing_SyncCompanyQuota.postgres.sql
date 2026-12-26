CREATE OR REPLACE PROCEDURE
billing.SyncCompanyQuota_57696016(p_companyID BIGINT, p_bonus BIGINT, INOUT p_runningTotal BIGINT, INOUT p_activeUsers BIGINT)
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
BEGIN
	-- 5. Top-Level INOUT Pointer Parameters + Schema-Qualified Procedure Name:
	-- Mutated pointer parameters (*runningTotal and activeUsers) become native SQL INOUT parameters
	-- executed via gormproc.CallInOut (pinned *sql.Conn on MySQL without multiStatements; 1-RTT CALL on Postgres).
	--
	p_runningTotal := p_runningTotal + (p_bonus);
	DECLARE
		_prev_0 p_activeUsers%TYPE := p_activeUsers;
	BEGIN
			SELECT COUNT(*)
			    INTO p_activeUsers
			    FROM users
			    WHERE company_id = p_companyID
			      AND deleted_at IS NULL;
			IF NOT FOUND THEN
					p_activeUsers := _prev_0;
			END IF;
	END;
END;
$$;