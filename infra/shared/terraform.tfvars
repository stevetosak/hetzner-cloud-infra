# Loaded by every plan of this Module, kluster's included, so the switch holds
# (infra/README.md#the-mesh-port). The mesh has a machine outside Hetzner:
# ts1-wk1 dials the Hetzner machines on UDP 51821 from behind NAT.
allow_mesh_udp = true
