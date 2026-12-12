"""Checks the Alertmanager config that core/monitoring deploys: it loads, each
alert takes its route, and the message of the Alert Chat is one that Telegram
accepts. A fault here means that no alert arrives, and nothing tells of it.
CI runs it (rules-check.yml); run it after each render:

    python3 -I core/monitoring/alertmanager_test.py

It reads the config and the template from the render, and runs amtool from the
Alertmanager image the render deploys, so a chart bump moves the check with it.
Needs docker and PyYAML, as check-rules.sh does."""

import base64
import html.parser
import json
import pathlib
import re
import subprocess
import tempfile
import unittest

import yaml

RENDER = (pathlib.Path(__file__).parent / "kube-prometheus-stack.yaml").read_text()
IMAGE = re.search(r'quay\.io/prometheus/alertmanager:[^"\s]+', RENDER).group()
CONFIG_DIR = "/etc/alertmanager/config"
TELEGRAM_LIMIT = 4096


def deployed_files():
    """The files of the Secret that holds the config, by name."""
    for text in RENDER.split("\n---\n"):
        if "name: alertmanager-kps-alertmanager" in text:
            doc = yaml.safe_load(text)
            if doc["kind"] == "Secret":
                return {k: base64.b64decode(v).decode() for k, v in doc["data"].items()}
    raise LookupError("no Secret alertmanager-kps-alertmanager in the render")


FILES = deployed_files()
CONFIG = yaml.safe_load(FILES["alertmanager.yaml"])


def amtool(*args, data=None):
    """Runs amtool on the deployed files and returns what it prints."""
    with tempfile.TemporaryDirectory() as tmp:
        work = pathlib.Path(tmp)
        work.chmod(0o755)
        for name, content in FILES.items():
            (work / name).write_text(content)
        if data is not None:
            (work / "data.json").write_text(json.dumps(data))
        done = subprocess.run(
            ["docker", "run", "--rm", "--network", "none", "-v", f"{work}:{CONFIG_DIR}:ro",
             "--entrypoint", "/bin/amtool", IMAGE, *args],
            capture_output=True, text=True)
    if done.returncode:
        raise AssertionError(f"amtool {args[0]}: {done.stdout}{done.stderr}")
    return done.stdout


class Config(unittest.TestCase):
    def test_loads(self):
        amtool("check-config", f"{CONFIG_DIR}/alertmanager.yaml")

    def test_routes(self):
        for labels, receiver, repeat in [
            ({"alertname": "Watchdog", "severity": "none"}, "healthchecks", "1m"),
            ({"alertname": "InfoInhibitor", "severity": "none"}, "null", "12h"),
            ({"alertname": "VPAResized", "severity": "info"}, "null", "12h"),
            ({"alertname": "VPAResizeFailed", "severity": "warning"}, "telegram", "12h"),
            ({"alertname": "NodeOutOfService", "severity": "critical"}, "telegram", "4h"),
            ({"alertname": "RuleWithoutSeverity"}, "telegram", "12h"),
        ]:
            with self.subTest(labels["alertname"]):
                tree = amtool("config", "routes", "test", "--tree",
                              f"--config.file={CONFIG_DIR}/alertmanager.yaml",
                              *(f"{k}={v}" for k, v in labels.items()))
                self.assertEqual(tree.split()[-1], receiver)
                self.assertEqual(self.repeat_interval(tree), repeat)

    @staticmethod
    def repeat_interval(tree):
        """The repeat interval of the route that amtool's tree ends in."""
        root = CONFIG["route"]
        matchers = re.findall(r"── \{(.*)\}", tree)
        route = next((r for r in root["routes"]
                      if matchers and ",".join(m.replace(" ", "") for m in r["matchers"]) == matchers[-1]), {})
        return route.get("repeat_interval", root["repeat_interval"])


def alert(name, severity="warning", status="firing", **annotations):
    labels = {"alertname": name, "namespace": "demo"}
    if severity:
        labels["severity"] = severity
    return {"status": status, "labels": labels, "annotations": annotations}


def message(*alerts):
    [telegram] = next(r for r in CONFIG["receivers"] if r["name"] == "telegram")["telegram_configs"]
    assert telegram["parse_mode"] == "HTML"
    return amtool("template", "render", "--template.type=html",
                  f"--template.glob={CONFIG['templates'][0]}",
                  f"--template.text={telegram['message']}",
                  f"--template.data={CONFIG_DIR}/data.json", data={"alerts": alerts})


class TelegramText(html.parser.HTMLParser):
    """Reads a message as Telegram does, and refuses what Telegram refuses: a
    tag that is not ours or not closed, and a bare < or &."""

    def __init__(self, source):
        super().__init__(convert_charrefs=False)
        self.text, self.open = "", 0
        if bare := re.search(r"&(?!(lt|gt|amp|quot|#\d+);)|<(?!/?b>)", source):
            raise AssertionError(f"not escaped: {source[bare.start():][:40]!r}")
        self.feed(source)
        self.close()
        if self.open:
            raise AssertionError("a <b> is not closed")

    def handle_starttag(self, tag, attrs):
        self.open += 1

    def handle_endtag(self, tag):
        self.open -= 1

    def handle_data(self, data):
        self.text += data

    def handle_entityref(self, name):
        self.text += html.unescape(f"&{name};")

    def handle_charref(self, name):
        self.text += html.unescape(f"&#{name};")


class Message(unittest.TestCase):
    maxDiff = None

    def test_one_alert(self):
        self.assertEqual(
            message(alert("PublicHostDown", "critical", summary="doma.tosak.net does not answer",
                          description="The probe fails for 5 minutes.")),
            "🔴 <b>CRITICAL</b> (firing)\n"
            "<b>doma.tosak.net does not answer</b>\n"
            "The probe fails for 5 minutes.")

    def test_one_solved_alert(self):
        self.assertEqual(
            message(alert("PublicHostDown", "critical", "resolved", summary="doma.tosak.net does not answer",
                          description="The probe fails for 5 minutes.")),
            "✅ <b>SOLVED</b> (critical)\n"
            "<b>doma.tosak.net does not answer</b>")

    def test_the_worst_first_and_one_description_for_each_name(self):
        self.assertEqual(
            message(
                alert("Memory", summary="a is full", description="Raise the request."),
                alert("Memory", summary="b is full", description="Raise the request."),
                alert("Down", "critical", summary="c is down", description="Start it."),
                alert("Memory", "warning", "resolved", summary="d is full", description="Raise the request."),
                alert("NoSeverity", "", summary="e", description="Give the rule a severity.")),
            "🔴 <b>CRITICAL</b> (firing)\n"
            "<b>c is down</b>\n"
            "Start it.\n\n"
            "🟠 <b>WARNING</b> (firing)\n"
            "<b>a is full</b>\n"
            "Raise the request.\n\n"
            "<b>b is full</b>\n\n"
            "⚪ <b>UNKNOWN SEVERITY</b> (firing)\n"
            "<b>e</b>\n"
            "Give the rule a severity.\n\n"
            "✅ <b>SOLVED</b> (warning)\n"
            "<b>d is full</b>")

    # The summary of a chart rule names no object, so each alert keeps its
    # description, a solved one too.
    def test_a_chart_alert_keeps_its_description(self):
        def chart(pod, status="firing"):
            return alert("KubePodCrashLooping", status=status, summary="Pod is crash looping.",
                         description=f"Pod demo/{pod} waits.", runbook_url="https://runbooks.example/x")
        self.assertEqual(
            message(chart("a"), chart("b"), chart("c", "resolved")),
            "🟠 <b>WARNING</b> (firing)\n"
            "<b>Pod is crash looping.</b>\nPod demo/a waits.\n\n"
            "<b>Pod is crash looping.</b>\nPod demo/b waits.\n\n"
            "✅ <b>SOLVED</b> (warning)\n"
            "<b>Pod is crash looping.</b>\nPod demo/c waits.")

    def test_an_alert_with_no_annotations_shows_its_name(self):
        self.assertEqual(message(alert("Bare")), "🟠 <b>WARNING</b> (firing)\n<b>Bare</b>")

    def test_alert_text_is_escaped(self):
        hostile = "a <b> & </b> <script> \"x\" 'y' + `z` {{ .Labels }} &amp; <pod> *_[](~"
        sent = message(alert("Hostile", summary=hostile, description=hostile))
        self.assertEqual(TelegramText(sent).text, f"🟠 WARNING (firing)\n{hostile}\n{hostile}")

    # Each size of text, from a few words to text that escaping makes five
    # times longer, in a group of 80: always inside the limit, the first alert
    # always shown, and every alert shown or counted.
    def test_many_alerts_fit(self):
        for text in ["short", "long text " * 60, "<&'>\"" * 400, "🔴Ж" * 600]:
            with self.subTest(text[:10]):
                firing = [alert(f"Rule{i % 9}", "critical" if i % 3 else "warning",
                                summary=f"No{i} {text}", description=text) for i in range(60)]
                solved = [alert("Rule", status="resolved", summary=f"No{i} {text}") for i in range(60, 80)]
                sent = message(*firing, *solved)
                seen = TelegramText(sent).text
                self.assertLessEqual(len(sent), TELEGRAM_LIMIT)
                self.assertLessEqual(len(seen.encode("utf-16-le")) // 2, TELEGRAM_LIMIT)
                self.assertTrue(seen.startswith("🔴 CRITICAL (firing)\nNo1 "), seen[:80])
                hidden = re.search(r"\n\n… and (\d+) more: grafana\.tosak\.net$", seen)
                shown = len(re.findall(r"^No\d+ ", seen, re.M))
                self.assertEqual(shown + (int(hidden.group(1)) if hidden else 0), 80)


if __name__ == "__main__":
    unittest.main()
