package templates

const familyURL = "https://account.alive.org.tw/profile/member-details#family"

func renderFamilyInvitation(locale, to string) Email {
	c := map[string]struct{ church, subject, message, action, footer string }{
		"zh-Hant": {"哈利路亞家教會", "你收到一份家庭成員邀請", "邀請自發出起 7 天內有效。請登入會員中心，在「家庭成員」查看邀請。確認是你的家人後，再按「接受」和「確認連結」。", "查看家庭邀請", "若不認識邀請人，請拒絕。已撤回或過期的邀請不會顯示。"},
		"zh-Hans": {"哈利路亚家教会", "你收到一份家庭成员邀请", "邀请自发出起 7 天内有效。请登录会员中心，在「家庭成员」查看邀请。确认是你的家人后再接受并确认关联。", "查看家庭邀请", "不认识邀请人请拒绝。已撤回或过期的邀请不会显示。"},
		"en":      {"Hallelujah Home Church", "You have a family invitation", "Sign in and check Family members within 7 days of the invitation. Accept and confirm only if you recognize your family member.", "View invitation", "Decline unfamiliar invitations. Withdrawn or expired invitations no longer appear."},
		"ja":      {"ハレルヤ・ホーム・チャーチ", "家族の招待が届きました", "招待から7日以内にログインし、家族の一覧で招待を確認してください。ご家族であることを確認してから承認してください。", "招待を確認", "心当たりのない招待は拒否してください。撤回済みまたは期限切れの招待は表示されません。"},
		"ko":      {"할렐루야 홈 교회", "가족 초대가 도착했습니다", "초대 발송 후 7일 이내에 로그인하여 가족 목록에서 초대를 확인하세요. 가족이 맞는 경우에만 수락하고 연결을 확인하세요.", "초대 보기", "모르는 사람의 초대는 거절하세요. 취소되거나 만료된 초대는 표시되지 않습니다."},
	}[locale]
	return Email{To: to, Subject: c.subject, Body: c.message + "\n\n" + c.action + " " + familyURL + "\n\n" + c.footer + "\n", HTMLBody: brandedEmailHTMLV3(locale, c.church, c.subject, c.message, c.action, familyURL, c.footer)}
}
