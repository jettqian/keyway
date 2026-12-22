package store

import (
	"context"
	"testing"
)

func TestDeleteChannel(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		owner                          int64
		ids, order, wantIDs, wantOrder string
		legacy                         *int64
		fail                           bool
	}{
		{"保留顺序", 7, "[3,2,1]", "[3,4,2,1]", "[3,1]", "[3,4,1]", nil, false},
		{"已关闭", 7, "[1]", "[2,1]", "[1]", "[1]", nil, false},
		{"最后一个", 7, "[2]", "[2]", "[]", "[]", nil, false},
		{"旧字段", 7, "", "", "", "", i64Ptr(2), false},
		{"其他用户", 8, "[2]", "[2]", "[2]", "[2]", nil, false},
		{"清理失败回滚", 7, "[2]", "[2]", "[2]", "[2]", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t)
			ch := Channel{ID: 2, UserID: 7, Name: "测试", Type: "openai"}
			if err := st.db.Create(&ch).Error; err != nil {
				t.Fatal(err)
			}
			tk := Token{UserID: tc.owner, KeyEnc: []byte{1}, Restricted: 1, ChannelID: tc.legacy, ChannelIDsJSON: tc.ids, ChannelOrderJSON: tc.order}
			if err := st.db.Create(&tk).Error; err != nil {
				t.Fatal(err)
			}
			if tc.fail {
				if err := st.db.Exec("CREATE TRIGGER reject_update BEFORE UPDATE ON tokens BEGIN SELECT RAISE(ABORT, '模拟写入失败'); END").Error; err != nil {
					t.Fatal(err)
				}
			}
			deleted, err := st.DeleteChannel(context.Background(), 7, 2)
			if deleted == tc.fail || (err != nil) != tc.fail {
				t.Fatalf("删除结果 %v, %v", deleted, err)
			}
			var count int64
			if err := st.db.Model(&Channel{}).Where("id = ?", 2).Count(&count).Error; err != nil || (count == 1) != tc.fail {
				t.Fatalf("剩余渠道 %d, %v", count, err)
			}
			var got Token
			if err := st.db.First(&got, tk.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.ChannelID != nil || got.ChannelIDsJSON != tc.wantIDs || got.ChannelOrderJSON != tc.wantOrder || got.RouteFilter() == nil {
				t.Fatalf("渠道 %v, 启用 %q, 顺序 %q, 限定 %d", got.ChannelID, got.ChannelIDsJSON, got.ChannelOrderJSON, got.Restricted)
			}
		})
	}
}
