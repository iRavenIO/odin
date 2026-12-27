package cache

import "strings"

// Rights are the commands that the user of an installation may send to a server that installations share, as rules of
// ACL SETUSER: those the client and its library send, and those the scripts of the products call. It is a list of what
// is allowed, so that a command nobody thought of is refused: some give the names of keys whatever the user's key
// pattern is (SCAN, RANDOMKEY, CLUSTER GETKEYSINSLOT), and such a command must never be added.
var Rights = strings.Fields(`
	+ping +info +command +client|setinfo +cluster|slots +cluster|shards +eval +evalsha +time
	+get +getdel +set +del +exists +type +expire +pexpire +pttl +incr +incrby +sadd +srem +smembers +scard
	+hget +hset +hsetnx +hmget +hgetall +hdel +hexists +hincrby +hkeys +hlen +hrandfield
	+zadd +zrem +zscore +zcount +zrange +zrangebyscore +zremrangebyscore`)
