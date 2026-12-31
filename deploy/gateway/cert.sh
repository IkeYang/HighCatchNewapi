#!/bin/bash
# Local CA private key never leaves the operator's private directory.
set -euo pipefail
umask 077
cd "${1:?private-directory}"
ip=${2:?IPv4 address}
issuer=${3:-$PWD}
[[ "$issuer" = /* && "$ip" =~ ^[0-9.]+$ ]]
if [[ "$issuer" = "$PWD" && ! -e ca.key && ! -e highcatch-v7-ca.pem ]]
then
  # The leaf uses one IP SAN. Intersect a permitted and excluded reserved
  # DNS subtree to allow no DNS names. A bare "." is rejected by Go x509.
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -sha256 -days 3650 \
   -keyout ca.key -out highcatch-v7-ca.pem -subj '/CN=HighCatch V7 Private CA' \
   -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' -addext 'keyUsage=critical,keyCertSign,cRLSign' \
   -addext "nameConstraints=critical,permitted;IP:$ip/255.255.255.255,permitted;DNS:v7.invalid,excluded;DNS:v7.invalid"
fi
test -f "$issuer/ca.key" && test -f "$issuer/highcatch-v7-ca.pem" || exit 1
if [[ ! -e server.key && ! -e server.crt ]]
then
  openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout server.key -out server.csr \
    -subj '/CN=HighCatch V7 Gateway'
  openssl x509 -req -in server.csr -CA "$issuer/highcatch-v7-ca.pem" -CAkey "$issuer/ca.key" -CAcreateserial \
    -out server.crt -days 365 -sha256 -extfile <(cat <<EOF
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=serverAuth
subjectAltName=IP:$ip
EOF
)
fi
openssl verify -purpose sslserver -verify_ip "$ip" -CAfile "$issuer/highcatch-v7-ca.pem" server.crt
cmp <(openssl pkey -in server.key -pubout) <(openssl x509 -in server.crt -pubkey -noout)
openssl x509 -in server.crt -enddate -noout
