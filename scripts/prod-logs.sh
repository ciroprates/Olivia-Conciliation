#!/usr/bin/env bash
#
# prod-logs.sh — puxa logs de um serviço em produção (EC2) via AWS SSM, sem SSH.
#
# Produção não tem SSH: o acesso é via AWS SSM (mesmo canal do deploy). Este
# script acha a instância pela tag Project=Olivia, localiza o container do
# serviço pedido e imprime as últimas N linhas de log. Requer AWS CLI
# configurado com credencial que tenha acesso a EC2 + SSM na conta de produção.
#
# Uso:
#   scripts/prod-logs.sh [serviço] [linhas]
#
# Exemplos:
#   scripts/prod-logs.sh                 # olivia-api, 200 linhas (padrão)
#   scripts/prod-logs.sh olivia-api 500  # 500 linhas do serviço de processamento
#   scripts/prod-logs.sh nginx 200       # logs do proxy (útil p/ 401/403/502)
#   scripts/prod-logs.sh backend 200     # logs do backend Go
#
# Dica: para logs ao vivo, use uma sessão interativa:
#   aws ssm start-session --target <INSTANCE_ID>
#   cd <APP_DIR> && sudo docker compose logs -f --tail=100 olivia-api

set -euo pipefail

SERVICE="${1:-olivia-api}"
LINES="${2:-200}"
REGION="${AWS_REGION:-us-east-1}"
TAG_KEY="${DEPLOY_TAG_KEY:-Project}"
TAG_VALUE="${DEPLOY_TAG_VALUE:-Olivia}"

echo ">> Buscando instância (tag ${TAG_KEY}=${TAG_VALUE}, running)..." >&2
INSTANCE_ID=$(aws ec2 describe-instances \
  --region "$REGION" \
  --filters "Name=tag:${TAG_KEY},Values=${TAG_VALUE}" "Name=instance-state-name,Values=running" \
  --query "Reservations[0].Instances[0].InstanceId" --output text)

if [ -z "$INSTANCE_ID" ] || [ "$INSTANCE_ID" == "None" ]; then
  echo "ERRO: nenhuma instância running com a tag ${TAG_KEY}=${TAG_VALUE}." >&2
  exit 1
fi
echo ">> Instância: $INSTANCE_ID  |  serviço: $SERVICE  |  linhas: $LINES" >&2

# Localiza o container pelo nome (tolera prefixos de recreate manual, ex.: 3e8f..._app-<svc>-1)
REMOTE_CMD="CID=\$(sudo docker ps -a --filter name=${SERVICE} --format '{{.ID}}' | head -1); \
if [ -z \"\$CID\" ]; then echo 'Container do serviço ${SERVICE} não encontrado. Rodando:'; sudo docker ps --format '{{.Names}}'; exit 1; fi; \
echo \"=== ${SERVICE} (\$CID) — status ===\"; sudo docker ps -a --filter id=\$CID --format '{{.Status}}'; \
echo \"=== últimas ${LINES} linhas ===\"; sudo docker logs --tail ${LINES} \$CID 2>&1"

CMD_ID=$(aws ssm send-command \
  --region "$REGION" \
  --instance-ids "$INSTANCE_ID" \
  --document-name "AWS-RunShellScript" \
  --comment "prod-logs ${SERVICE}" \
  --parameters "commands=[\"${REMOTE_CMD//\"/\\\"}\"]" \
  --query "Command.CommandId" --output text)

echo ">> Comando SSM: $CMD_ID (aguardando)..." >&2
for _ in $(seq 1 20); do
  ST=$(aws ssm get-command-invocation --region "$REGION" \
        --command-id "$CMD_ID" --instance-id "$INSTANCE_ID" \
        --query "Status" --output text 2>/dev/null || echo Pending)
  [ "$ST" != "InProgress" ] && [ "$ST" != "Pending" ] && break
  sleep 3
done

aws ssm get-command-invocation --region "$REGION" \
  --command-id "$CMD_ID" --instance-id "$INSTANCE_ID" \
  --query "StandardOutputContent" --output text

ERR=$(aws ssm get-command-invocation --region "$REGION" \
  --command-id "$CMD_ID" --instance-id "$INSTANCE_ID" \
  --query "StandardErrorContent" --output text)
[ -n "$ERR" ] && { echo "=== STDERR ===" >&2; echo "$ERR" >&2; }
