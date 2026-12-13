-- The gateway can migrate its own schema but has no cluster-wide privileges.
\getenv gateway_password INFERGATE_DB_PASSWORD
CREATE ROLE gateway LOGIN PASSWORD :'gateway_password';
CREATE SCHEMA infergate AUTHORIZATION gateway;
ALTER ROLE gateway IN DATABASE infergate SET search_path = infergate;
