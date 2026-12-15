# SIA business mode

Business mode lets companies rent SIA's pooled model with capacity kept free
for them. Node owners decide whether to serve them; the companies pay the
serving nodes, and a fee goes to the treasury.

## Who controls it

Three **business keys** (separate from the release-signing key). Any two must
sign an announcement for it to count. Their public keys are in
`node/internal/bizterms/bizterms.go`:

```
24c01b70d7a406a0555a3f77d55b822bd3b2bfb6622790f9be238f9b1197c92a
8005e9aba99e1eae760e464ce5dc7b696ce22be58ce96742c7f1c9ccd302518e
fb4624bfca8cf4c72829009b0e1d26106c5737974fa86714fa0e571e62500a4d
```

Keep each private key file offline, with a different trusted person, and
backed up. Losing one key is fine (two are enough); if one is stolen, replace
the keys in a release.

## The announcement

```
vyrion-release business-new -network main -seq 1 -fee 500 -minprice 0.002 -out vyrion-business.json
```

Then edit `customers` in the file:

```json
"customers": [
  {"id": "acme", "name": "Acme Ltd", "addr": "<the customer's SIA wallet address>", "reserved": 2}
]
```

- `addr` is the customer's **SIA wallet address**: the customer runs a Vyrion
  node, and its address is shown on its Mining page ("SIA wallet"). It asks
  SIA through the wallet or its node's RPC (`siaask`).
- `reserved`: how many sessions each serving node keeps free for this
  customer (0–4; all customers together at most 8).
- `fee` is in basis points (500 = 5%, at most 1000 = 10%).
- `treasury` defaults to the dev fund address.
- `seq` must go up with every new announcement. To switch business mode off,
  publish a higher `seq` with `-enabled=false`.

Each of two key holders signs, in turn:

```
vyrion-release business-sign -key business-key-1.key vyrion-business.json
vyrion-release business-sign -key business-key-2.key vyrion-business.json
vyrion-release business-verify vyrion-business.json
```

Publish it: create (or edit) a GitHub release with the tag `business-terms`
in VyrionNet/Vyrion and upload `vyrion-business.json` as an asset. Nodes
check it every 10 minutes and also pass the newest valid announcement to each
other. A node can load it at once with
`vyrion-cli businessterms "$(cat vyrion-business.json)"`.

## Node owners

Mining page › Mine SIA › tick "Serve business customers" and set the least you
charge businesses per 1,000 tokens. Business customers' answers then use your
node (with the reserved sessions kept free for them); you are paid your share
and the treasury its fee, both settled on-chain like other SIA payments.
Nothing is used without that tick.
