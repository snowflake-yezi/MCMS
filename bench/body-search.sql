\set ON_ERROR_STOP on
BEGIN;
CREATE TEMP TABLE bench_mail (
    message_id bigint PRIMARY KEY,
    mailbox_id integer NOT NULL,
    search_vector tsvector NOT NULL
);

INSERT INTO bench_mail
SELECT sequence_id, 1 + sequence_id % 47,
       to_tsvector('simple', '客户 来信 项目 订单 ' || sequence_id || ' ' ||
           CASE WHEN sequence_id % 100 = 0 THEN '申请 退款 '
                WHEN sequence_id % 2 = 0 THEN '申请 发票 '
                ELSE '物流 查询 ' END)
FROM generate_series(1, 100000) AS sequence_id;
CREATE INDEX ON bench_mail USING gin (search_vector);
ANALYZE bench_mail;

CREATE TEMP TABLE bench_samples (keyword text, elapsed_ms double precision);
DO $$
DECLARE
    keyword text;
    sample integer;
    started_at timestamptz;
    matches integer;
BEGIN
    FOREACH keyword IN ARRAY ARRAY['退款', '发票'] LOOP
        FOR sample IN 0..50 LOOP
            started_at := clock_timestamp();
            SELECT count(*) INTO matches FROM (
                SELECT message_id FROM bench_mail
                WHERE search_vector @@ plainto_tsquery('simple', keyword)
                ORDER BY ts_rank(search_vector, plainto_tsquery('simple', keyword)) DESC, message_id DESC
                LIMIT 20
            ) AS first_page;
            IF matches <> 20 THEN RAISE EXCEPTION 'Expected 20 results for %', keyword; END IF;
            IF sample > 0 THEN
                INSERT INTO bench_samples VALUES (keyword, extract(epoch FROM clock_timestamp() - started_at) * 1000);
            END IF;
        END LOOP;
    END LOOP;
END $$;

SELECT keyword, count(*) AS warm_queries,
       round(percentile_cont(0.5) WITHIN GROUP (ORDER BY elapsed_ms)::numeric, 2) AS p50_ms,
       round(percentile_cont(0.95) WITHIN GROUP (ORDER BY elapsed_ms)::numeric, 2) AS p95_ms
FROM bench_samples GROUP BY keyword ORDER BY keyword;
ROLLBACK;
