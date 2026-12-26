CREATE OR REPLACE PROCEDURE
QueryJoinsAllPatterns_69676571()
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
DECLARE
	v_company_Name TEXT := '';
	v_u_Name TEXT := '';
	v_u_Company_Name TEXT := '';
	v_joinedUser_ID BIGINT := 0;
	v_joinedUser_Name TEXT := '';
	v_joinedUser_Age SMALLINT := 0;
	v_joinedUser_Role TEXT := '';
	v_joinedUser_CompanyID BIGINT := 0;
	v_joinedUser_UpdatedAt TIMESTAMP;
	v_joinedUser_DeletedAt TIMESTAMP;
	v_joinedUser_Company_ID BIGINT := 0;
	v_joinedUser_Company_Name TEXT := '';
	v_joinedUser_Company_Alive BOOLEAN := FALSE;
BEGIN
	-- 10. Joins: Generics Joins (clause.Has, clause.LeftJoin.Association, AssociationFrom),
	-- Traditional string Joins, Association Preloading Joins (Joins/InnerJoins + conditional),
	-- and Derived-Table Subquery Joins.
	--
	-- Generics Joins API
	v_company_Name := 'Acme';
	v_u_Name := 'Alice';
	v_u_Company_Name := 'Acme';
	PERFORM users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    INNER JOIN companies AS Company ON users.company_id = Company.id
	    WHERE users.deleted_at IS NULL;
	DECLARE
		_prev_0 v_joinedUser_ID%TYPE := v_joinedUser_ID;
		_prev_1 v_joinedUser_Name%TYPE := v_joinedUser_Name;
		_prev_2 v_joinedUser_Age%TYPE := v_joinedUser_Age;
		_prev_3 v_joinedUser_Role%TYPE := v_joinedUser_Role;
		_prev_4 v_joinedUser_CompanyID%TYPE := v_joinedUser_CompanyID;
		_prev_5 v_joinedUser_UpdatedAt%TYPE := v_joinedUser_UpdatedAt;
		_prev_6 v_joinedUser_DeletedAt%TYPE := v_joinedUser_DeletedAt;
		_prev_7 v_joinedUser_Company_ID%TYPE := v_joinedUser_Company_ID;
		_prev_8 v_joinedUser_Company_Name%TYPE := v_joinedUser_Company_Name;
		_prev_9 v_joinedUser_Company_Alive%TYPE := v_joinedUser_Company_Alive;
	BEGIN
			SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
			    INTO v_joinedUser_ID, v_joinedUser_Name, v_joinedUser_Age, v_joinedUser_Role, v_joinedUser_CompanyID, v_joinedUser_UpdatedAt, v_joinedUser_DeletedAt, v_joinedUser_Company_ID, v_joinedUser_Company_Name, v_joinedUser_Company_Alive
			    FROM users
			    LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.name = v_company_Name
			    WHERE users.name = v_u_Name
			      AND users.deleted_at IS NULL
			    ORDER BY users.id ASC
			    LIMIT 1;
			IF NOT FOUND THEN
					v_joinedUser_ID := _prev_0;
					v_joinedUser_Name := _prev_1;
					v_joinedUser_Age := _prev_2;
					v_joinedUser_Role := _prev_3;
					v_joinedUser_CompanyID := _prev_4;
					v_joinedUser_UpdatedAt := _prev_5;
					v_joinedUser_DeletedAt := _prev_6;
					v_joinedUser_Company_ID := _prev_7;
					v_joinedUser_Company_Name := _prev_8;
					v_joinedUser_Company_Alive := _prev_9;
			END IF;
	END;
	PERFORM users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, t.name AS t__name
	    FROM users
	    LEFT JOIN (SELECT name FROM companies) AS t ON t.name = v_u_Company_Name
	    WHERE users.deleted_at IS NULL;
	-- Traditional raw string joins & parameterized joins
	PERFORM users.name, emails.email
	    FROM users
	    left join emails on emails.user_id = users.id
	    WHERE users.deleted_at IS NULL;
	PERFORM users.name, emails.email
	    FROM users
	    left join emails on emails.user_id = users.id
	    left join credit_cards on credit_cards.user_id = users.id AND credit_cards.number = '411111111111';
	-- Association Preloading Joins: Joins("Company"), InnerJoins("Company"), conditional Joins
	PERFORM users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    LEFT JOIN companies AS Company ON users.company_id = Company.id
	    WHERE users.deleted_at IS NULL;
	PERFORM users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    INNER JOIN companies AS Company ON users.company_id = Company.id
	    WHERE users.deleted_at IS NULL;
	PERFORM users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.alive = TRUE
	    WHERE users.deleted_at IS NULL;
	-- Joins a Derived Table (using non-reserved alias `u` for PostgreSQL 16 compatibility)
	PERFORM orders.id, orders.user_id, orders.amount, orders.finished_at, orders.created_at
	    FROM orders
	    join (SELECT MAX(orders.finished_at) as latest FROM orders left join users u on orders.user_id = u.id WHERE u.age > 18 GROUP BY orders.user_id) q on orders.finished_at = q.latest;
END;
$$;