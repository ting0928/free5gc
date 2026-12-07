#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077
: "${CORE_NS:?set CORE_NS to the disposable core namespace}"
[[ $CORE_NS != */* && -e /run/netns/$CORE_NS ]] || { echo 'Unknown core namespace' >&2; exit 2; }
if ! [[ /proc/self/ns/net -ef /run/netns/$CORE_NS ]]; then
    exec ip netns exec "$CORE_NS" bash "$0"
fi
[[ ! /proc/self/ns/net -ef /proc/1/ns/net ]] || { echo 'Refusing the host network namespace' >&2; exit 2; }
limit=${LIMIT_BYTES:-52428800}
[[ $limit =~ ^[1-9][0-9]{0,14}$ ]] || { echo 'LIMIT_BYTES must be a positive integer of at most 15 digits' >&2; exit 2; }
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
url=http://127.0.0.4:8000/nudr-dr/v2/policy-data/ues/imsi-208930000000001/sm-data
case ${UDR_AUTH_MODE:-bearer} in
    bearer) : "${UDR_BEARER_TOKEN:?supply an authorized UDR bearer token}"; printf 'Authorization: Bearer %s\n' "$UDR_BEARER_TOKEN" > "$tmp/headers"; unset UDR_BEARER_TOKEN ;;
    oauth-off) [[ ${UDR_LAB_ONLY:-0} == 1 && -z ${UDR_BEARER_TOKEN:-} ]] || exit 2; : > "$tmp/headers" ;;
    *) echo 'Unknown UDR_AUTH_MODE' >&2; exit 2 ;;
esac
request=(curl --silent --show-error --noproxy '*' --http2-prior-knowledge --max-time 10 --header "@$tmp/headers" --write-out '%{http_code}')
get=(--get --data-urlencode 'snssai={"sst":1,"sd":"010203"}' --data-urlencode 'dnn=internet' "$url")
expect(){
    [[ $1 == "$2" ]] || { echo "Expected HTTP $2, received $1" >&2; exit 1; }
}
expect "$("${request[@]}" -o "$tmp/before" "${get[@]}")" 200
export LIMIT_BYTES=$limit
# TS 29.519 SmPolicyDataPatch writes umData, not the operator's umDataLimits subscription.
mongosh 'mongodb://127.0.0.1:27017/free5gc' --quiet --eval '
    const rule = {limitId:"umc-limit-1",umLevel:"SESSION_LEVEL",
        scopes:{"01010203":{snssai:{sst:1,sd:"010203"},dnn:["internet"]}},
        usageLimit:{totalVolume:Long(process.env.LIMIT_BYTES)}};
    const r=db.getCollection("policyData.ues.smData").updateOne({ueId:"imsi-208930000000001"},
        {$set:{"umDataLimits.umc-limit-1":rule}});
    if(r.matchedCount!==1) { print("Missing test subscription"); quit(1) }' >/dev/null
jq -nc --argjson volume "$limit" '{umData:{"umc-limit-1":{limitId:"umc-limit-1",umLevel:"SESSION_LEVEL",
    scopes:{"01010203":{snssai:{sst:1,sd:"010203"},dnn:["internet"]}},allowedUsage:{totalVolume:$volume}}}}' > "$tmp/patch"
expect "$("${request[@]}" -o "$tmp/result" -X PATCH -H 'Content-Type: application/json' --data-binary "@$tmp/patch" "$url")" 204
expect "$("${request[@]}" -o "$tmp/result" "${get[@]}")" 200
jq -e --argjson volume "$limit" '
    .umDataLimits["umc-limit-1"].usageLimit.totalVolume == $volume and
    .umDataLimits["umc-limit-1"].scopes["01010203"] == {snssai:{sst:1,sd:"010203"},dnn:["internet"]} and
    .umData["umc-limit-1"].allowedUsage.totalVolume == $volume' "$tmp/result" >/dev/null
echo "imsi-208930000000001 internet: PATCH 204, GET 200, $limit bytes available"
