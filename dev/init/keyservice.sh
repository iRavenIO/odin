#!/bin/sh
# Development only. Waits for the key service, turns on transit and makes the keys, and one policy per role of a product.
set -e
n=0
until bao status >/dev/null 2>&1; do
  n=$((n + 1))
  if [ "$n" -gt 60 ]; then echo "key service did not answer"; exit 1; fi
  sleep 1
done
if ! bao secrets list | grep -q '^transit/'; then bao secrets enable transit; fi
# keyservice.txt is made from the table of products (pkg/product). It has a line for each key, each token, and each
# thing that a role may do with a key.
list=/keyservice.txt
words() { sed -n "s/^$1 //p" "$list"; }
for key in $(words key)
do
  if ! bao read "transit/keys/$key" >/dev/null 2>&1; then bao write -f "transit/keys/$key" >/dev/null; fi
done
for role in $(words role)
do
  words "may $role" | while read -r act key; do
    printf 'path "transit/%s/%s" { capabilities = ["update"] }\n' "$act" "$key"
  done | bao policy write "odin-$role" - >/dev/null
done
for role in $(words token)
do
  if ! bao token lookup "odin-dev-$role" >/dev/null 2>&1; then bao token create -id="odin-dev-$role" -policy="odin-$role" >/dev/null; fi
done
echo "transit keys, policies and tokens ready"
