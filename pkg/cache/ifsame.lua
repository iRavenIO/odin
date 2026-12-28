-- Writes or removes a key only if it still holds what was read. ARGV: that value, the new life in milliseconds or 0 to
-- remove the key, the new value.
if redis.call('GET', KEYS[1]) ~= ARGV[1] then
  return 0
end
if ARGV[2] == '0' then
  redis.call('DEL', KEYS[1])
else
  redis.call('SET', KEYS[1], ARGV[3], 'PX', ARGV[2])
end
return 1
