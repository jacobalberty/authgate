#!/bin/sh
# Sends web traffic arriving from NetBird peers to Squid and drops everything
# else they try to route through this host.
set -eu
CAP_IF=${CAP_IFACE:-wt0}
# Space separated IPv4 addresses of DNS servers peers may reach through here.
DNS_SERVERS=${DNS_SERVERS:-}

rm -f /run/intercept-ready

# Block first, so nothing gets out before the rest is in place. The mangle table
# is used because NetBird manages the filter table and could accept the traffic
# before a rule there is reached. Redirected traffic is not forwarded, so it does
# not pass this chain.
for ipt in iptables ip6tables; do
    "$ipt" -t mangle -F FORWARD
    "$ipt" -t mangle -A FORWARD -i "$CAP_IF" -j DROP
done

for dns in $DNS_SERVERS; do
    for proto in udp tcp; do
        iptables -t mangle -I FORWARD 1 -i "$CAP_IF" -d "$dns" -p "$proto" --dport 53 -j ACCEPT
    done
done

redirect() {
    iptables -t nat -C PREROUTING -i "$CAP_IF" -p tcp --dport "$1" -j REDIRECT --to-port "$2" 2>/dev/null ||
        iptables -t nat -I PREROUTING 1 -i "$CAP_IF" -p tcp --dport "$1" -j REDIRECT --to-port "$2"
}
redirect 80 3129
redirect 443 3130

touch /run/intercept-ready
exec sleep infinity
