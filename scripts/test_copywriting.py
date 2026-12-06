import json
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path


class CopywritingCheck(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        repo = Path(__file__).resolve().parents[1]
        self.write("internal/server/templates/page.html", "")
        for name in ("scripts/check-copywriting", "copywriting/terminology.json"):
            target = self.root / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(repo / name, target)

    def write(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")

    def check(self):
        return subprocess.run([self.root / "scripts/check-copywriting"], cwd=self.root,
                              capture_output=True, text=True, check=False)

    def test_warning_context_and_dynamic_branches(self):
        self.write("internal/server/templates/page.html", """
<!-- 为您打造 -->
<h1>订单管理</h1><p>订单管理。</p>
<button>{{if eq .Mode "测试"}}让每一次转账都放心{{else}}复制 UID{{end}}</button>
<input placeholder="请填写收款账号并核对API密钥">
<meta name="description" content="全新体验">
<p aria-label="订单，，状态">🚀</p>
<style>/* 匠心打造 */ .cell::before { content: '免手续费' }</style>
<script>// 开启您的支付之旅
alert('暂时无法读取订单,请重试');
</script>
<button>这是一个需要在窄屏复核是否完整显示的长按钮</button>
""")
        result = self.check()
        self.assertEqual(result.returncode, 1)
        for rule in ("duplicate", "formula", "spacing", "slogan", "punctuation",
                     "decoration", "claim", "ascii-punctuation", "length"):
            self.assertIn(f"[{rule}]", result.stdout)
        for ignored in ("为您打造", "匠心打造", "开启您的支付之旅"):
            self.assertNotIn(ignored, result.stdout)

    def test_go_and_translations_ignore_comments_keys_and_tests(self):
        self.write("internal/server/example.go", '// 卓越\nconst Message = "商家订单号有误"')
        self.write("internal/server/example_test.go", 'const example = "匠心打造"')
        self.write("locales/zh.json", json.dumps({"非凡": "无限可能"}, ensure_ascii=True))
        result = self.check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("example.go:2: error [term]", result.stdout)
        self.assertIn("zh.json:1: warning [slogan]", result.stdout)
        for word in ("卓越", "匠心打造", "非凡"):
            self.assertNotIn(word, result.stdout)

    def test_exact_exception_and_warning_exit_status(self):
        name = "internal/server/templates/page.html"
        self.write(name, "<p>外部字段名为商家订单号</p><p>为您打造</p>")
        exception = {"rule": "term", "path": name, "text": "外部字段名为商家订单号",
                     "reason": "演示第三方协议的原始字段名"}
        self.write("copywriting/exceptions.json", json.dumps([exception]))
        result = self.check()
        self.assertEqual(result.returncode, 0)
        self.assertIn("warning [formula]", result.stdout)
        self.write(name, "<p>商家订单号</p>")
        self.assertEqual(self.check().returncode, 1)
        self.write(name, "")
        self.write("internal/server/templates/other.html", "<p>外部字段名为商家订单号</p>")
        self.assertEqual(self.check().returncode, 1)

    def test_templates_alert_lengths_and_cli_sources(self):
        long_error = "请联系商户核对订单。" * 10
        self.write("internal/server/templates/page.html", """
<h1>订单详情</h1><p>在此查看订单详情。</p>
<button {{if eq .Kind "卓越"}}aria-label='{{or .Name "全新体验"}}'{{end}}>
{{printf "开启您的%s之旅" .Name}}</button>
<script>alert('%s')</script>
""".replace("alert('%s')", f"alert('{long_error}')"))
        self.write("cmd/litepay-db/main.go", f'fmt.Fprintln(os.Stderr, "{long_error}")')
        self.write("main.go", 'errors.New("订单创建失败。。")')
        self.write("cmd/apiverify/main.go", 'errors.New("匠心打造")')
        result = self.check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("page.html:2: warning [duplicate]", result.stdout)
        self.assertIn("page.html:3: warning [slogan]", result.stdout)
        self.assertIn("page.html:4: warning [formula]", result.stdout)
        self.assertIn("page.html:5: warning [length]", result.stdout)
        self.assertIn("cmd/litepay-db/main.go:1: warning [length]", result.stdout)
        self.assertIn("main.go:1: error [punctuation]", result.stdout)
        for ignored in ("卓越", "匠心打造"):
            self.assertNotIn(ignored, result.stdout)

    def test_absolute_claim_needs_an_exact_exception_with_evidence(self):
        name = "internal/server/templates/page.html"
        claim = "站内转账免手续费"
        self.write(name, f"<p>{claim}</p><p>转账费用以平台显示为准</p>")
        result = self.check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("error [claim]", result.stdout)
        self.assertNotIn("转账费用以平台显示为准", result.stdout)

        exception = {"rule": "claim", "path": name, "text": claim, "reason": "示例平台的站内转账说明"}
        self.write("copywriting/exceptions.json", json.dumps([exception]))
        result = self.check()
        self.assertEqual(result.returncode, 2)
        self.assertIn("evidence", result.stderr)

        exception["evidence"] = "https://exchange.example/fees#internal-transfers"
        self.write("copywriting/exceptions.json", json.dumps([exception]))
        self.assertEqual(self.check().returncode, 0)

        self.write(name, f"<p>{claim}，永久有效</p>")
        self.assertEqual(self.check().returncode, 1)

    def test_trailing_period_rule(self):
        self.write("internal/server/templates/page.html", """
<h1>订单管理。</h1>
<h2>{{if .Done}}已核销。{{else}}待付款{{end}}</h2>
<button type="button">关闭订单。</button>
<input type="submit" value="提交申请。">
<a class="btn" href="/orders">查看订单。</a>
""")
        result = self.check()
        self.assertEqual(result.returncode, 1)
        for line in (2, 3, 4, 5, 6):
            self.assertIn(f"page.html:{line}: error [trailing-period]", result.stdout)

        self.write("internal/server/templates/page.html", """
<h1>订单管理</h1>
<h2>待付款</h2>
<p>在此查看订单详情。</p>
<button type="button">关闭订单</button>
<input type="submit" value="提交申请">
<a class="btn" href="/orders">查看订单</a>
""")
        clean = self.check()
        self.assertEqual(clean.returncode, 0)
        self.assertNotIn("[trailing-period]", clean.stdout)

    def test_generic_confirm_rule(self):
        self.write("internal/server/templates/page.html", """
<form method="post" data-confirm="确认关闭订单？">
  <button type="submit">确定</button>
</form>
<form method="post" data-confirm="确认执行操作？">
  <button><span>提交</span></button>
</form>
<form method="post" data-confirm="确认执行？">
  <input type="submit" value="确定">
</form>
<form method="post" data-confirm="确认分支？">
  <button type="submit">{{if .Ok}}提交{{else}}关闭订单{{end}}</button>
</form>
""")
        result = self.check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("page.html:3: error [generic-confirm]", result.stdout)
        self.assertIn("page.html:6: error [generic-confirm]", result.stdout)
        self.assertIn("page.html:9: error [generic-confirm]", result.stdout)
        self.assertIn("page.html:12: error [generic-confirm]", result.stdout)

        self.write("internal/server/templates/page.html", """
<form method="post" data-confirm="确认关闭订单？">
  <button type="submit">关闭订单</button>
  <button type="submit"><span>确定</span><span>关闭</span></button>
  <button type="button">确定</button>
  <button type="reset">提交</button>
  <input type="button" value="确定">
</form>
<form method="post">
  <button type="submit">确定</button>
  <input type="submit" value="提交">
</form>
""")
        clean = self.check()
        self.assertEqual(clean.returncode, 0)
        self.assertNotIn("[generic-confirm]", clean.stdout)

    def test_state_conflation_rule(self):
        self.write("internal/server/templates/page.html", """
<p>支付成功，商品已发货</p>
<p>付款成功并已交付</p>
<p>退款已到账</p>
<p>退款已到账，请核对原账户</p>
<p>款项已到账，商品已发货</p>
<p>订单已核销，商品已交付</p>
""")
        self.write("internal/server/example.go", 'const Notice = "该笔退款已到账，请查收"')
        result = self.check()
        self.assertEqual(result.returncode, 1)
        for line in (2, 3, 4, 5, 6, 7):
            self.assertIn(f"page.html:{line}: error [state-conflation]", result.stdout)
        self.assertIn("example.go:1: error [state-conflation]", result.stdout)

        self.write("internal/server/templates/page.html", """
<p>款项已到账，商品交付进度请以商城订单为准</p>
<p>订单已核销，商城是否已发货以商城订单为准</p>
<p>支付成功不代表商品已发货，交付进度请以商城订单为准</p>
<p>退款凭证已登记，请核对原付款账户的实际到账情况</p>
<p>退款记录仅登记退款凭证，不代表退款已到账，请核对原付款账户</p>
<p>退款记录仅记录退款凭证，是否退款已到账请核对原交易所账户</p>
<p>请勿将凭证登记等同于退款已到账，须核对原付款账户</p>
""")
        self.write("internal/server/example.go", 'const Notice = "退款凭证已登记，请核对原付款账户的实际到账情况"')
        clean = self.check()
        self.assertEqual(clean.returncode, 0)
        self.assertNotIn("[state-conflation]", clean.stdout)
