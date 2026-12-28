-- Writes a value only if the key still holds what was read. ARGV: whether there was a value, that value, the new one.
local now = redis.call('GET', KEYS[1])
if (ARGV[1] == '1' and now == ARGV[2]) or (ARGV[1] == '0' and not now) then
  redis.call('SET', KEYS[1], ARGV[3])
  return 1
end
return 0
