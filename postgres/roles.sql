-- Kept out of the migrations because creating roles needs admin rights.
\getenv migrator_password PG_MIGRATOR_PASSWORD
CREATE ROLE migrator LOGIN PASSWORD :'migrator_password';

\getenv storefront_password PG_STOREFRONT_PASSWORD
CREATE ROLE storefront LOGIN PASSWORD :'storefront_password';

\getenv event_consumer_password PG_EVENT_CONSUMER_PASSWORD
CREATE ROLE event_consumer LOGIN PASSWORD :'event_consumer_password';

ALTER DATABASE :"DBNAME" OWNER TO migrator;
REVOKE TEMPORARY ON DATABASE :"DBNAME" FROM PUBLIC;
REVOKE ALL ON DATABASE postgres FROM PUBLIC;
