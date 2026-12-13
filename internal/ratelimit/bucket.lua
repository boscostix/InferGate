-- Both keys carry the same tenant hash tag. One unit (request or token)
-- is stored as 60,000 credits, so per-millisecond refill is integral.
local bucket, reservation = KEYS[1], KEYS[2]
local rpm, tpm = tonumber(ARGV[1]), tonumber(ARGV[2])
local mode, amount = ARGV[3], tonumber(ARGV[4])
local scale = 60000
local pending = redis.call('GET', reservation)

if mode == 'reserve' then
    -- Never turn an ambiguous admission into permission to execute twice.
    if pending then return -1 end
    if amount > tpm then return -2 end
elseif not tonumber(pending) then
    -- Already completed or expired. Never recreate a missing reservation.
    return 0
end

local clock = redis.call('TIME')
local now = clock[1] * 1000 + math.floor(clock[2] / 1000)
local state = redis.call('HMGET', bucket, 'at', 'requests', 'tokens')
local previous = tonumber(state[1]) or now
now = math.max(now, previous)
local function refill(balance, rate)
    if not balance then return rate * scale end
    return math.min(rate * scale, tonumber(balance) + (now - previous) * rate)
end
local requests = refill(state[2], rpm)
local tokens = refill(state[3], tpm)

if mode == 'reserve' then
    local charge = tonumber(ARGV[5]) * scale
    local wait = math.max((charge - requests) / rpm, (amount * scale - tokens) / tpm)
    if wait > 0 then return math.ceil(wait) end
    requests = requests - charge
    tokens = tokens - amount * scale
elseif mode == 'reported' then
    -- Negative balances represent usage in excess of the initial estimate.
    tokens = math.min(tpm * scale, tokens + (tonumber(pending) - amount) * scale)
elseif mode == 'unknown' then
    amount = tonumber(pending)
else
    return redis.error_reply('invalid quota operation')
end

-- Keep debt until normal refill has restored the full bucket. Completed
-- records are tombstones; their expiry cannot trigger another refund.
local ttl = scale + math.max(scale, math.ceil((tpm * scale - tokens) / tpm))
redis.call('HSET', bucket, 'at', now, 'requests', requests, 'tokens', tokens)
redis.call('PEXPIRE', bucket, ttl)
if mode == 'reserve' then
    redis.call('SET', reservation, amount, 'PX', ARGV[6])
else
    redis.call('SET', reservation, mode .. ':' .. amount, 'EX', 120)
end
return 0
