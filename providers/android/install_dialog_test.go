package android

import "testing"

func TestInstallDialogFocused(t *testing.T) {
	tests := []struct {
		name string
		dump string
		want bool
	}{
		{
			name: "vivo intercept focused",
			dump: "mCurrentFocus=Window{9f4c3d2 u0 com.android.packageinstaller/com.android.packageinstaller.PackageInterceptActivity}",
			want: true,
		},
		{
			name: "activity without a focused window",
			dump: "mFocusedApp=AppWindowToken{abc token=Token{def ActivityRecord{123 u0 com.android.packageinstaller/com.android.packageinstaller.PackageInstallerActivity t42}}}",
			want: false,
		},
		{
			name: "vivo account verify",
			dump: "mCurrentFocus=Window{aaa u0 com.bbk.account/com.bbk.account.activity.AccountVerifyActivity}",
			want: true,
		},
		{
			name: "miui installer",
			dump: "mCurrentFocus=Window{bbb u0 com.miui.packageinstaller/com.miui.packageInstaller.ui.InstallerActivity}",
			want: true,
		},
		{
			name: "launcher focused",
			dump: "mCurrentFocus=Window{ccc u0 com.bbk.launcher2/com.bbk.launcher2.Launcher}",
			want: false,
		},
		{
			name: "settings focused",
			dump: "mCurrentFocus=Window{ddd u0 com.android.settings/com.android.settings.Settings$WifiSettingsActivity}",
			want: false,
		},
		{
			name: "unrelated installer mention",
			dump: "mSurface=Surface(name=com.android.packageinstaller)",
			want: false,
		},
		{
			name: "empty",
			dump: "",
			want: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := installDialogFocused(test.dump, "0"); got != test.want {
				t.Fatalf("installDialogFocused(%q) = %v, want %v", test.dump, got, test.want)
			}
		})
	}
}
