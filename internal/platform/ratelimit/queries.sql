-- name: Hit :one
INSERT INTO platform.rate_limits AS r (bucket, window_start)
VALUES (@bucket, @window_start)
ON CONFLICT (bucket, window_start) DO UPDATE SET count = r.count + 1
RETURNING r.count;

-- name: DeleteOld :execrows
DELETE FROM platform.rate_limits
WHERE (bucket, window_start) IN (
  SELECT o.bucket, o.window_start FROM platform.rate_limits o
  WHERE o.window_start < @started_before
  LIMIT @page_size
);

-- name: GiveBack :exec
UPDATE platform.rate_limits SET count = count - 1
WHERE bucket = @bucket AND window_start = @window_start AND count > 0;
