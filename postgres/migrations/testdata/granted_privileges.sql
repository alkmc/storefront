WITH grants AS (
    SELECT
        format('%s %s.%s', grantee, table_schema, table_name) AS target,
        string_agg(privilege_type, ', ' ORDER BY privilege_type) AS privileges
    FROM information_schema.table_privileges
    WHERE table_schema NOT IN ('pg_catalog', 'information_schema') AND grantee <> current_user
    GROUP BY grantee, table_schema, table_name
)
SELECT jsonb_object_agg(target, privileges)
FROM grants;
