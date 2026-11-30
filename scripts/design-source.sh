#!/bin/sh
# Read one reviewed upstream document. Project rules remain in DESIGN.md.
set -eu

usage() {
    cat <<'HELP'
用法：scripts/design-source.sh --list | <资料名>
单项查询将固定版本的原文输出到标准输出。离线时可直接阅读根目录 DESIGN.md。

impeccable         已有页面的层次及可用性审查
ui-ux              交互与可访问性速查
taste              独立展示页的视觉方向和浏览器检查方法
frontend-design    根据读者、任务和内容确定视觉方向
awesome-design-md  Wise 的金融界面设计记录，供对照阅读
stripe             LitePay 选定的 Stripe 视觉参考
vercel-web         Web 界面实现审查
emil-motion        动效审查
HELP
}

if [ "$#" -eq 0 ]; then
    usage
    exit 0
fi
if [ "$#" -ne 1 ]; then
    usage >&2
    exit 2
fi

case "$1" in
    --list|--help|-h) usage; exit 0 ;;
    impeccable) path='pbakaus/impeccable/89dd7ea1627fa5a68fc528212293fa9e46ee8972/.agents/skills/impeccable/reference/critique.md' ;;
    ui-ux) path='nextlevelbuilder/ui-ux-pro-max-skill/8dcc92c1970fa40d204dcdcce42bda9862371501/src/ui-ux-pro-max/templates/base/quick-reference.md' ;;
    taste) path='Leonxlnx/taste-skill/952435f63acece7d2fcb4b4d3c1786c1c43603e0/README.md' ;;
    frontend-design) path='anthropics/skills/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/frontend-design/SKILL.md' ;;
    awesome-design-md) path='VoltAgent/awesome-design-md/fcc70284932276d085f01ef9f83edde90b1258cb/design-md/wise/DESIGN.md' ;;
    stripe) path='VoltAgent/awesome-design-md/fcc70284932276d085f01ef9f83edde90b1258cb/design-md/stripe/DESIGN.md' ;;
    vercel-web) path='vercel-labs/agent-skills/5a37a6329fbad3666c3207392a6a7c0110e92efb/skills/web-design-guidelines/references/command.md' ;;
    emil-motion) path='emilkowalski/skills/cdc447ac47ade70daa931b5134a56f9ba0b26e95/skills/review-animations/SKILL.md' ;;
    *) usage >&2; exit 2 ;;
esac

if ! curl -q --proto '=https' --fail --silent --show-error --connect-timeout 10 --max-time 45 \
    "https://raw.githubusercontent.com/$path"; then
    echo '读取资料失败。可继续使用本地 DESIGN.md 和 docs/design/ 中的评估记录。' >&2
    exit 1
fi
