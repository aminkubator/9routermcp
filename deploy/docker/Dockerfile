# For 9router running in Docker. Static binary (make build), so no base image.
#   docker build -t 9routermcp:local -f Dockerfile .   (context = dir with the 9routermcp binary)
#   docker run -d --name 9routermcp --restart unless-stopped --network <9router's network> \
#     --user <uid owning 9router data> --read-only --cap-drop ALL --security-opt no-new-privileges \
#     -v <9router data>:/data:ro -v <state dir>:/state -p 127.0.0.1:8092:8092 \
#     --env-file 9routermcp.env 9routermcp:local
# env: NINEROUTERMCP_ADDR=0.0.0.0:8092 NINEROUTERMCP_ROUTER_URL=http://9router:20128
#      NINEROUTERMCP_DATA_DIR=/data NINEROUTERMCP_AUDIT_FILE=/state/audit.jsonl
FROM scratch
COPY 9routermcp /9routermcp
ENTRYPOINT ["/9routermcp", "serve"]
