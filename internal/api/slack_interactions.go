package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/hitl"
	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
	"github.com/GuangxiZheng/kekkai-ai/internal/slackinteract"
	"github.com/GuangxiZheng/kekkai-ai/internal/store"
)

// slackBodyMax は、Slackの押下の本文の上限。Slackのペイロードはこれより十分小さい。
const slackBodyMax = 256 << 10

// slackDecideTimeout は、押下の処理（承認の確定まで）に待てる時間。Slackは3秒以内の応答を求めるため、
// これを超えるときは確定を待たずに応答する（その場合は押し直しになる）。
const slackDecideTimeout = 2500 * time.Millisecond

// slackReplyTimeout は、押下の結果を response_url に書き戻すときに待てる時間。
const slackReplyTimeout = 10 * time.Second

// slackInteractions は、Slackの承認ボタンの押下を受け付ける（POST /v1/slack/interactions）。
//
// 認証はAPIキーの代わりに、Slackアプリの Signing Secret による署名検証で行う（httpx のゲートは
// このパスを認証なしで通す）。押下を受けたら、Slackへの応答（3秒以内）より先に承認・却下を確定させ、
// そのあとで response_url に結果を書き戻す（元の通知のボタンを、結果の文に置き換える）。
// 書き戻しはベストエフォートで、確定には影響しない。
func (s *Server) slackInteractions(w http.ResponseWriter, r *http.Request) {
	// Signing Secret がなければ、この機能は無効。存在も示さない。
	if s.opts.SlackSigningKey == "" {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定したパスは存在しません。")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, slackBodyMax)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge, "リクエストの本文が大きすぎます。")
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "本文を読めませんでした。")
		return
	}
	// 署名の検証。一致しない、時刻のずれが大きい（古い本文の再送）ときは受け付けない。
	// 一致しない署名は、押下でなく偽造の可能性があるため、内容はログに出さない。
	if err := slackinteract.VerifySignature(s.opts.SlackSigningKey, r.Header.Get("X-Slack-Signature"),
		r.Header.Get("X-Slack-Request-Timestamp"), raw, time.Now()); err != nil {
		s.log.Warn("Slackボタンの押下の署名を検証できませんでした", "reason", err.Error())
		httpx.WriteError(w, http.StatusUnauthorized, httpx.CodeUnauthorized, "署名の検証に失敗しました。")
		return
	}
	p, err := slackinteract.Parse(raw)
	if err != nil {
		// 署名は正しいが形が違う（Slack側の仕様変更など）。中身はログに出さない。
		s.log.Warn("Slackボタンの押下の本文を読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "本文の形式が正しくありません。")
		return
	}
	if p.Type != "block_actions" {
		// 対応していない種類（ショートカットなど）。エラーにすると Slack が再送するため、受領だけしておく。
		writeOK(w)
		return
	}

	// 押下ごとに承認・却下を確定させる。通常は1件。復唱は、最後に処理した押下の結果を使う。
	text := ""
	for _, a := range p.Actions {
		var approve bool
		switch a.ActionID {
		case "review.approve":
			approve = true
		case "review.reject":
			approve = false
		default:
			s.log.Warn("知らないボタンの押下を受けました", "action_id_len", len(a.ActionID))
			continue
		}
		verb := "却下"
		if approve {
			verb = "承認"
		}
		if !p.User.Allowed(s.opts.SlackApproverIDs) {
			s.log.Warn("許可されていないSlackユーザーが承認ボタンを押しました")
			text = slackinteract.ResultText(a.Value, verb, p.User.DisplayName(), p.User.ID, "denied")
			continue
		}
		status := s.decideBySlack(r, a.Value, approve, p.User)
		text = slackinteract.ResultText(a.Value, verb, p.User.DisplayName(), p.User.ID, status)
	}

	// 先に Slack に応答する（3秒以内）。そのあとで結果を書き戻す。
	writeOK(w)
	if text != "" && p.ResponseURL != "" {
		client := s.opts.SlackReplyClient
		if client == nil {
			client = httpx.NewOutboundClient(slackReplyTimeout, nil)
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), slackReplyTimeout)
			defer cancel()
			slackinteract.Reply(ctx, client, p.ResponseURL, text, s.log)
		}()
	}
}

// decideBySlack は、ボタンの押下で承認または却下を確定させる。結果を書き戻す文に使う
// 承認レコードの状態を返す（確定できたときは approved か rejected。できなかったときは現在の状態か、空）。
func (s *Server) decideBySlack(r *http.Request, reviewID string, approve bool, user slackinteract.User) string {
	if reviewID == "" || len(reviewID) > 64 {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), slackDecideTimeout)
	defer cancel()
	_, outcome, err := s.opts.Reviews.Decide(ctx, reviewID, approve, hitl.Decision{
		Approver: user.DisplayName(), KeyFP: user.Fingerprint(),
	}, time.Now())
	switch {
	case err == nil:
		if outcome == hitl.OutcomeConflict {
			// 現在の状態と違う結果（すでに承認済みを却下するなど）。状態は応答から改めて読む。
			v, gerr := s.opts.Reviews.Get(context.WithoutCancel(r.Context()), reviewID)
			if gerr != nil {
				return ""
			}
			return v.Review.Status
		}
		if approve {
			return store.StatusApproved
		}
		return store.StatusRejected
	case errors.Is(err, store.ErrNotFound):
		// 承認レコードがない（存在しない、保存期間を過ぎて消えた）。
		return ""
	default:
		s.log.Error("Slackボタンの押下で承認を確定できませんでした", "error", err.Error())
		return ""
	}
}
