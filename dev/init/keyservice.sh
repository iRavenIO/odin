#!/bin/sh
# Development only. Waits for the key service, turns on transit and makes one key per product and purpose, one policy per product, and two for Forseti and for Brokkr.
set -e
n=0
until bao status >/dev/null 2>&1; do
  n=$((n + 1))
  if [ "$n" -gt 60 ]; then echo "key service did not answer"; exit 1; fi
  sleep 1
done
if ! bao secrets list | grep -q '^transit/'; then bao secrets enable transit; fi
for key in odin-odin-settings odin-heimdall-settings odin-huginn-settings odin-saga-settings odin-muninn-settings odin-vor-settings odin-forseti-settings odin-brokkr-settings odin-heimdall-secrets odin-heimdall-signing odin-huginn-providers odin-muninn-spaces odin-vor-streams odin-vor-receipt odin-vor-persons odin-forseti-signing odin-brokkr-signing odin-brokkr-bundles odin-signed-test odin-mail-address
do
  if ! bao read "transit/keys/$key" >/dev/null 2>&1; then bao write -f "transit/keys/$key" >/dev/null; fi
done

# One policy per product. A product seals and opens with its own keys; its settings it can only open, because Odin
# seals them. Every product can seal an address for the mail service, and only Odin can open it.
rule() { printf 'path "transit/%s/%s" { capabilities = ["update"] }\n' "$1" "$2"; }
own() { rule encrypt "$1"; rule decrypt "$1"; }
{ own odin-odin-settings; own odin-mail-address
  for p in heimdall huginn saga muninn vor forseti brokkr; do rule encrypt "odin-$p-settings"; done; } | bao policy write odin-odin - >/dev/null
{ own odin-heimdall-secrets; own odin-heimdall-signing; rule decrypt odin-heimdall-settings; rule encrypt odin-mail-address; } | bao policy write odin-heimdall - >/dev/null
{ own odin-huginn-providers; rule decrypt odin-huginn-settings; rule encrypt odin-mail-address; } | bao policy write odin-huginn - >/dev/null
{ rule decrypt odin-saga-settings; rule encrypt odin-mail-address; } | bao policy write odin-saga - >/dev/null
{ own odin-muninn-spaces; rule decrypt odin-muninn-settings; rule encrypt odin-mail-address; } | bao policy write odin-muninn - >/dev/null
{ own odin-vor-streams; own odin-vor-receipt; own odin-vor-persons; rule decrypt odin-vor-settings; rule encrypt odin-mail-address; } | bao policy write odin-vor - >/dev/null
# Forseti has a policy for each of its two services, because only one of them may open the signing key.
{ own odin-forseti-signing; rule decrypt odin-forseti-settings; } | bao policy write odin-forseti-effective - >/dev/null
rule decrypt odin-forseti-settings | bao policy write odin-forseti-documents - >/dev/null
# So has Brokkr: the service that opens uploaded archives may never open the signing key.
{ own odin-brokkr-signing; rule decrypt odin-brokkr-settings; } | bao policy write odin-brokkr-sign - >/dev/null
{ own odin-brokkr-bundles; rule decrypt odin-brokkr-settings; } | bao policy write odin-brokkr-library - >/dev/null
for p in forseti-effective forseti-documents brokkr-sign brokkr-library
do
  if ! bao token lookup "odin-dev-$p" >/dev/null 2>&1; then bao token create -id="odin-dev-$p" -policy="odin-$p" >/dev/null; fi
done
echo "transit keys, policies and tokens ready"
