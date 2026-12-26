CREATE PROCEDURE queryjoinsallpatterns_d9e4c934()
BEGIN
	DECLARE v_company_Name TEXT DEFAULT '';
	DECLARE v_u_Name TEXT DEFAULT '';
	DECLARE v_u_Company_Name TEXT DEFAULT '';
	DECLARE v_joinedUser_ID BIGINT DEFAULT 0;
	DECLARE v_joinedUser_Name TEXT DEFAULT '';
	DECLARE v_joinedUser_Age TINYINT DEFAULT 0;
	DECLARE v_joinedUser_Role TEXT DEFAULT '';
	DECLARE v_joinedUser_CompanyID BIGINT DEFAULT 0;
	DECLARE v_joinedUser_UpdatedAt DATETIME;
	DECLARE v_joinedUser_DeletedAt DATETIME;
	DECLARE v_joinedUser_Company_ID BIGINT DEFAULT 0;
	DECLARE v_joinedUser_Company_Name TEXT DEFAULT '';
	DECLARE v_joinedUser_Company_Alive BOOLEAN DEFAULT FALSE;
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	-- 10. Joins: Generics Joins (clause.Has, clause.LeftJoin.Association, AssociationFrom),
	-- Traditional string Joins, Association Preloading Joins (Joins/InnerJoins + conditional),
	-- and Derived-Table Subquery Joins.
	--
	-- Generics Joins API
	SET v_company_Name = "Acme";
	SET v_u_Name = "Alice";
	SET v_u_Company_Name = "Acme";
	SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    INNER JOIN companies AS Company ON users.company_id = Company.id
	    WHERE users.deleted_at IS NULL;
	SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    INTO v_joinedUser_ID, v_joinedUser_Name, v_joinedUser_Age, v_joinedUser_Role, v_joinedUser_CompanyID, v_joinedUser_UpdatedAt, v_joinedUser_DeletedAt, v_joinedUser_Company_ID, v_joinedUser_Company_Name, v_joinedUser_Company_Alive
	    FROM users
	    LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.name = v_company_Name
	    WHERE users.name = v_u_Name
	      AND users.deleted_at IS NULL
	    ORDER BY users.id ASC
	    LIMIT 1;
	SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, t.name AS t__name
	    FROM users
	    LEFT JOIN (SELECT name FROM companies) AS t ON t.name = v_u_Company_Name
	    WHERE users.deleted_at IS NULL;
	-- Traditional raw string joins & parameterized joins
	SELECT users.name, emails.email
	    FROM users
	    left join emails on emails.user_id = users.id
	    WHERE users.deleted_at IS NULL;
	SELECT users.name, emails.email
	    FROM users
	    left join emails on emails.user_id = users.id
	    left join credit_cards on credit_cards.user_id = users.id AND credit_cards.number = "411111111111";
	-- Association Preloading Joins: Joins("Company"), InnerJoins("Company"), conditional Joins
	SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    LEFT JOIN companies AS Company ON users.company_id = Company.id
	    WHERE users.deleted_at IS NULL;
	SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    INNER JOIN companies AS Company ON users.company_id = Company.id
	    WHERE users.deleted_at IS NULL;
	SELECT users.id, users.name, users.age, users.role, users.company_id, users.updated_at, users.deleted_at, Company.id AS Company__id, Company.name AS Company__name, Company.alive AS Company__alive
	    FROM users
	    LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.alive = 1
	    WHERE users.deleted_at IS NULL;
	-- Joins a Derived Table (using non-reserved alias `u` for PostgreSQL 16 compatibility)
	SELECT orders.id, orders.user_id, orders.amount, orders.finished_at, orders.created_at
	    FROM orders
	    join (SELECT MAX(orders.finished_at) as latest FROM orders left join users u on orders.user_id = u.id WHERE u.age > 18 GROUP BY orders.user_id) q on orders.finished_at = q.latest;
END;