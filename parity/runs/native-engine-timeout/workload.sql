INSERT INTO timeout_probe (amount)
SELECT sum(n) FROM (SELECT generate_series(1, 3000000) AS n) AS numbers
RETURNING amount::text AS total
