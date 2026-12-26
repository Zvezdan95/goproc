CREATE PROCEDURE billing.SyncCompanyQuota_57696016(IN p_companyID BIGINT, IN p_bonus BIGINT, INOUT p_runningTotal BIGINT, INOUT p_activeUsers BIGINT)
BEGIN
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 5. Top-Level INOUT Pointer Parameters + Schema-Qualified Procedure Name:
	-- Mutated pointer parameters (*runningTotal and activeUsers) become native SQL INOUT parameters
	-- executed via gormproc.CallInOut (pinned *sql.Conn on MySQL without multiStatements; 1-RTT CALL on Postgres).
	--
	SET p_runningTotal = p_runningTotal + (p_bonus);
	SELECT COUNT(*)
	    INTO p_activeUsers
	    FROM users
	    WHERE company_id = p_companyID
	      AND deleted_at IS NULL;
END;